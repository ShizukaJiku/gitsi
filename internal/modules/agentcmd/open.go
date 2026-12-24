package agentcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/agentexec"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Waits between reconnections, and how often idleness and the policy are checked (variables for tests).
var (
	retryFirst = 5 * time.Second
	retryMax   = time.Minute
	checkEvery = time.Second
)

// replaced says when gitsi's executable changed on disk (a variable for tests).
var replaced = install.Replaced

// errIdle closes a session nobody used.
var errIdle = errors.New("idle")

// closing is a reason of gitsi's own to end the session, as opposed to its owner closing it.
type closing struct{ error }

func openCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("agent open", env.Stderr)
	ask := fs.Bool("ask", false, "ask here before each command")
	idle := fs.Duration("idle", time.Hour, "close the session after this long without a command; 0 = never")
	rest, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 || *idle < 0 {
		return errors.New("usage: gitsi agent open [-ask] [-idle 1h]")
	}
	if *ask && !isTerminal(env.Stdin) {
		return errors.New("-ask needs a terminal to ask in")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// closing the window ends the commands too, not only Ctrl+C
	ctx, unhook := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP)
	defer unhook()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	scr := &screen{out: env.Stdout, quiet: env.Quiet}
	runner := &agentexec.Runner{Dir: cwd, Show: scr.show,
		Allowed: func() error { return allowed(policy.AgentExec) },
		Audit:   func(action, detail string) { _ = policy.Audit(env.Config.Policy, action, detail) },
	}
	if *ask {
		runner.Approve = newApprover(ctx, env.Stdin, scr).approve
	}

	opened, _ := machines.KnownMandate() // zero without one
	updated := replaced(ctx)
	var watcher sync.WaitGroup
	defer func() { cancel(nil); watcher.Wait() }()
	watcher.Go(func() {
		ticker := time.NewTicker(checkEvery)
		defer ticker.Stop()
		for leaving := false; ; {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			select {
			case <-updated:
				if *ask { // the terminal's input stays with this process: the new one could not ask
					scr.printf("gitsi was updated: this session goes on with the previous version until you close it and open it again.")
					updated = nil
				} else if _, err := hubNow(env, opened); err != nil {
					cancel(closing{err})
				} else if leaving {
					scr.printf("gitsi was updated: this session changes to the new version.")
					cancel(closing{module.ErrRestart})
				} else {
					leaving = runner.Leave()
				}
			default:
			}
			if err := allowed(policy.AgentExec); err != nil {
				cancel(closing{err})
			} else if *idle > 0 && runner.Idle() >= *idle {
				cancel(closing{errIdle})
			}
		}
	})

	link, _, err := connect(ctx, env, modeExec, agentexec.Capability, cwd)
	if err != nil && env.Restarted {
		link, err = reconnect(ctx, env, cwd, scr, *ask, opened, err)
	}
	if err != nil && errors.As(context.Cause(ctx), new(closing)) || errors.Is(err, module.ErrRestart) {
		cancel(closing{err})
		return ended(ctx, env, scr, *idle)
	}
	if err != nil {
		return err // the first time the user is looking: say it and end
	}
	_ = policy.Audit(env.Config.Policy, "agent.open", fmt.Sprintf("cwd=%s ask=%t idle=%s", cwd, *ask, *idle))
	scr.printf("Agent session open. Until it closes, the hub can run commands on this machine with your user's rights.")
	scr.printf("  Folder:   %s", cwd)
	if *ask {
		scr.printf("  Approval: you are asked before each command")
	} else {
		scr.printf("  Approval: none per command; to be asked each time, use -ask")
	}
	if *idle > 0 {
		scr.printf("  Closes:   with Ctrl+C, or after %s without commands", shortDuration(*idle))
	} else {
		scr.printf("  Closes:   with Ctrl+C")
	}
	scr.printf("  On the hub: gitsi agent run -- <program> [args]\n")

	for {
		_ = runner.Serve(ctx, link)
		if ctx.Err() != nil {
			break
		}
		scr.printf("The connection with the hub dropped; what was running was stopped. Reconnecting...")
		if link, err = reconnect(ctx, env, cwd, scr, *ask, opened, nil); err != nil {
			cancel(closing{err}) // without effect when ctx had already ended
			break
		}
		scr.printf("Connected again.")
	}
	return ended(ctx, env, scr, *idle)
}

// ended says and records why the session ended.
func ended(ctx context.Context, env *module.Env, scr *screen, idle time.Duration) error {
	reason, why := "closed here", closing{}
	if errors.As(context.Cause(ctx), &why) {
		if reason = why.Error(); why.error == errIdle {
			reason = "closed after " + shortDuration(idle) + " without commands"
		}
	}
	_ = policy.Audit(env.Config.Policy, "agent.close", reason)
	if why.error != nil && why.error != errIdle {
		return why.error
	}
	scr.printf("Agent session %s.", reason)
	return nil
}

// shortDuration is d without the zero units Go prints ("1h0m0s").
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// reconnect tries until it gets a session, ctx ends, or the failure is one that trying again does not fix. failed is why the
// connection just tried did not open, if one was.
func reconnect(ctx context.Context, env *module.Env, cwd string, scr *screen, ask bool, opened machines.Mandate, failed error) (*gateway.Link, error) {
	for wait := retryFirst; ; wait = min(2*wait, retryMax) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if failed != nil {
			hub, err := newHub(ctx, env, opened, failed)
			if errors.As(err, new(otherHub)) {
				return nil, err
			}
			if hub != "" {
				if err != nil {
					scr.printf("%s", agentexec.Printable(err.Error()))
				}
				if ask { // the terminal's input stays with this process: another one could not ask
					return nil, fmt.Errorf("the hub is %s now: open this session again", agentexec.Printable(hub))
				}
				scr.printf("The hub is %s now: this session goes on there.", agentexec.Printable(hub))
				return nil, module.ErrRestart // everything here was made for the hub it had
			}
			if err == nil && fault.Permanent(failed) {
				return nil, failed
			}
			scr.printf("Not yet: %v", errors.Join(failed, err))
		}
		if !transport.Sleep(ctx, wait) {
			return nil, ctx.Err()
		}
		var link *gateway.Link
		if link, _, failed = connect(ctx, env, modeExec, agentexec.Capability, cwd); failed == nil {
			return link, nil
		}
	}
}

// otherHub ends a session whose machine no longer belongs to the hub it was opened for.
type otherHub struct{ error }

// hubNow is the hub this machine uses now when the one of env changed machine, which a later mandate than opened proves, and "" when
// it is the same. The person opened the session for that hub: one paired by hand meanwhile does not get it.
func hubNow(env *module.Env, opened machines.Mandate) (string, error) {
	cfg, err := liveConfig()
	if err != nil {
		return "", nil // a write in progress: the next look tells
	}
	now, before := cfg.Hub, env.Config.Hub
	switch known, _ := machines.KnownMandate(); {
	case cfg.Role != config.RoleEdge:
		return "", otherHub{errors.New("this machine is the hub now")}
	case now.Host == before.Host || slices.Contains(now.Addresses, before.Host) || slices.Contains(before.Addresses, now.Host):
		return "", nil
	case known.Term > opened.Term:
		return now.Host, nil
	}
	return "", otherHub{fmt.Errorf("this machine was paired with another hub, %s: open the session again for that one", agentexec.Printable(now.Host))}
}

// newHub is hubNow or, when it still is the same, what cause says of it.
func newHub(ctx context.Context, env *module.Env, opened machines.Mandate, cause error) (string, error) {
	hub, err := hubNow(env, opened)
	if hub != "" || err != nil || env.Follow == nil {
		return hub, err
	}
	if hub, err = env.Follow(ctx, env.Config, cause); hub != "" {
		if _, other := hubNow(env, opened); other != nil {
			return "", other
		}
	}
	return hub, err
}

// screen prints what the session does. Several commands may write at once: every line carries its command's number and only whole
// lines are printed.
type screen struct {
	mu      sync.Mutex
	out     io.Writer
	quiet   bool // the commands and how they end, without their output
	partial map[string]string
}

func (s *screen) printf(format string, a ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.out, format+"\n", a...)
}

// maxPartial is how much of an unfinished line waits for its end.
const maxPartial = 4 << 10

func (s *screen) show(n int, e agentexec.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.partial == nil {
		s.partial = map[string]string{}
	}
	switch e.Type {
	case agentexec.EventStart:
		s.lines(n, ">", e.Data)
	case agentexec.EventOut, agentexec.EventErr:
		if s.quiet {
			return
		}
		key := fmt.Sprint(n, e.Type)
		text := s.partial[key] + agentexec.Printable(e.Data)
		end := strings.LastIndexByte(text, '\n') + 1
		if end == 0 && len(text) > maxPartial {
			end = len(text)
		}
		if s.partial[key] = text[end:]; end > 0 {
			s.lines(n, "|", strings.TrimSuffix(text[:end], "\n"))
		}
	case agentexec.EventDone:
		for _, t := range []string{agentexec.EventOut, agentexec.EventErr} {
			key := fmt.Sprint(n, t)
			if rest := s.partial[key]; rest != "" {
				s.lines(n, "|", rest)
			}
			delete(s.partial, key)
		}
		if e.Failure != "" {
			s.lines(n, "=", e.Failure+": "+agentexec.Printable(e.Message))
			return
		}
		s.lines(n, "=", fmt.Sprintf("exit %d in %s", e.Exit, (time.Duration(e.DurationMS)*time.Millisecond).String()))
	}
}

func (s *screen) lines(n int, mark, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		fmt.Fprintf(s.out, "#%d %s %s\n", n, mark, line)
	}
}

// approver asks the edge's owner about each command, one at a time.
type approver struct {
	scr   *screen
	lines <-chan string // what the owner types; closed at the end of the input

	turn sync.Mutex
	all  bool
}

func newApprover(ctx context.Context, in io.Reader, scr *screen) *approver {
	lines := make(chan string)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(in); sc.Scan(); {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	return &approver{scr: scr, lines: lines}
}

func (a *approver) approve(ctx context.Context, n int, _ agentexec.Request, cwd string) bool {
	a.turn.Lock()
	defer a.turn.Unlock()
	if a.all {
		return true
	}
	if ctx.Err() != nil {
		return false // it left while another command was being asked about
	}
	for drained := false; !drained; { // what was typed before the question does not answer it
		select {
		case _, open := <-a.lines:
			drained = !open
		case <-time.After(50 * time.Millisecond):
			drained = true
		}
	}
	a.scr.printf("#%d ? Run it in %s?  y = yes, n = no, a = yes to all until this session closes: ", n, agentexec.Printable(cwd))
	select {
	case line := <-a.lines:
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "a", "all":
			a.all = true
			return true
		case "y", "yes":
			return true
		}
	case <-ctx.Done():
		a.scr.printf("#%d ? No longer needed: the hub stopped waiting.", n)
	}
	return false
}
