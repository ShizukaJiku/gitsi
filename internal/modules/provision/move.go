package provision

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	hubserver "github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// `setup move` copies to another hub what this one holds: bridge repos, registered projects with their private values and the
// folders those name, the proxy's CAs and the agents' hosts. This hub keeps working (until -finish, in move_finish.go) and nothing is deleted on either side: a
// ref that moved on there stays, and a different file there is set aside. Running it again copies only what is missing.
// The new hub's side is in move_hub.go.

const moveUsage = "usage: gitsi setup move -host <new-hub-ip> -user <user-on-it> [-dry-run] [-port N] [-key file] [-yes]\n       gitsi setup move -finish | -undo [-dry-run] [-yes]"

func setupMoveCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("setup move", env.Stderr)
	host := fs.String("host", "", "the new hub's IP or name")
	user := fs.String("user", "", "user on the new hub")
	port := fs.Int("port", 0, "the new hub's SSH port (default 22)")
	key := fs.String("key", "", "private key (default ~/.ssh/gitsi_ed25519; created when missing)")
	dry := fs.Bool("dry-run", false, "show what would be copied and what the new hub lacks, without copying")
	yes := fs.Bool("yes", false, "do not ask before copying or handing over")
	finish := fs.Bool("finish", false, "copy what is left and hand over: this machine becomes an edge of the new hub and closes its SSH server")
	undo := fs.Bool("undo", false, "after -finish, make this machine the hub again, with what it held")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *finish || *undo {
		if fs.NArg() != 0 || *finish && *undo || *host != "" || *user != "" || *port != 0 || *key != "" {
			return errors.New(moveUsage)
		}
		return handoverCmd(ctx, env, runtime.GOOS, IsAdmin, *undo, *dry, *yes)
	}
	if env.Config.Role != config.RoleHub {
		return errors.New("this machine is not a hub: run setup move on the hub whose content you want to copy")
	}
	if fs.NArg() != 0 || *host == "" || *user == "" {
		return errors.New(moveUsage)
	}
	if err := errors.Join(safe.Host(*host), safe.Name("user", *user)); err != nil {
		return err
	}
	if *port < 0 || *port > 65535 {
		return fmt.Errorf("invalid port: %d (0-65535; 0 = 22)", *port)
	}
	if ip := net.ParseIP(*host); (ip != nil && ip.IsLoopback()) || isThisMachine(ctx, *host) {
		return fmt.Errorf("%s is this machine: -host is the new hub. Nothing was copied", *host)
	}
	hub, err := dialNewHub(ctx, env, *host, *user, *port, *key, true)
	if err != nil {
		return err
	}
	if err := moveTo(ctx, env, hub, *dry, *yes, false); err != nil {
		return err
	}
	if !*dry {
		err := env.Config.Update(func(c *config.Config) error {
			c.Move.Hub = config.Hub{Host: *host, User: *user, Port: *port, KeyFile: hub.keyFile, Alias: "gitsi-hub", OS: hub.os}
			return nil
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, "This machine is still the hub. To hand over to the new one: gitsi setup move -finish")
		_ = policy.Audit(env.Config.Policy, "setup.move", *user+"@"+*host)
	}
	return nil
}

// dialNewHub logs in to the new hub, pairing this machine with it first when needed, and learns its layout. With wait, it
// waits for that hub to admit this machine. This hub's configuration is not touched.
func dialNewHub(ctx context.Context, env *module.Env, host, user string, port int, key string, wait bool) (*newHub, error) {
	keyFile, err := ensureKey(ctx, env, key)
	if err != nil {
		return nil, err
	}
	t := hubssh.New(config.Hub{Host: host, User: user, Port: port, KeyFile: keyFile})
	login := initConnectionCheck
	if wait {
		login = func(ctx context.Context, t *transport.SSHExec) (transport.Result, error) {
			return waitAdmitted(ctx, env, t)
		}
	}
	res, err := login(ctx, t)
	if ctx.Err() != nil {
		return nil, err
	}
	if !wait && err != nil {
		return nil, err
	}
	if !loggedIn(res, err) {
		if fe, ok := fault.As(err); ok && !awaitsHub(err) {
			return nil, fe
		}
		if !awaitsHub(err) || !interactive(env) { // otherwise it was printed before waiting
			printHubCommand(env, err, host, port, user, keyFile)
		}
		return nil, errors.New("the new hub does not admit this machine yet: run the command above there, then this one again")
	}
	if hk, err := VerifyHostKey(ctx, hostScanner, host, port, "", ""); err == nil {
		fmt.Fprintf(env.Stdout, "New hub: %s@%s, fingerprint %s\n", user, host, hk.Fingerprint)
	}
	tmp, err := os.MkdirTemp("", "gitsi-move-") // the layout's cache: the usual one belongs to this machine's own hub
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	r := &hubview.Resolver{Transport: t, Config: &config.Config{Hub: config.Hub{Host: host, User: user, Port: port}}, CachePath: filepath.Join(tmp, "layout.json"),
		Dial: func(ctx context.Context, t transport.Transport, caps ...string) (*hubclient.Conn, error) {
			return hubclient.Dial(ctx, t, append(caps, hubserver.ReserveCap)...)
		}}
	lay, a, err := r.Announce(ctx)
	if err != nil {
		return nil, err
	}
	t.OS = a.OS
	g := &gitx.Git{Run: gitx.EnvRunner("GIT_SSH_COMMAND="+t.GitSSHCommand(), "GIT_TERMINAL_PROMPT=0")}
	return &newHub{Transport: t, lay: lay, git: g, keyFile: keyFile, os: a.OS, repos: lay.Repos, repoURL: func(repos, name string) string {
		return user + "@" + transport.PathHost(host) + ":" + strings.TrimRight(repos, "/") + "/" + name + ".git"
	}}, nil
}

// moveTo copies to hub what it lacks and checks it there. The last copy, the one of -finish, takes the waiting mailbox items too
// (earlier they would be delivered twice) and only prints problems.
func moveTo(ctx context.Context, env *module.Env, hub *newHub, dry, yes, last bool) error {
	end := env.Progress().Phase("Comparing both hubs")
	h, err := readHoldings(ctx, env, hub.lay.Home, last)
	var st hubState
	if err == nil {
		err = hub.call(ctx, env, moveStateOp, h.query(), &st)
	}
	end()
	if err != nil {
		return err
	}
	todo := h.missingIn(st)
	if !last {
		printMove(env, h, todo, st)
	}
	if err := h.fits(todo); err != nil {
		return err
	}
	if dry {
		fmt.Fprintln(env.Stdout, "\nNothing was copied (-dry-run).")
		return nil
	}
	if todo.empty() && last {
		return nil
	}
	if todo.empty() {
		fmt.Fprintln(env.Stdout, "\nThe new hub already holds all of it.")
		return nil
	}
	if !yes && !prompt.Confirm(env.Stdin, env.Stdout, "\nThis hub keeps working as it is. Copy it?") {
		return errors.New("cancelled: nothing was copied")
	}

	failed := pushRepos(ctx, env, hub, h, slices.Concat(todo.repos, todo.mirrors))
	if ctx.Err() != nil {
		return fmt.Errorf("stopped (%w): run the same command again and it goes on", ctx.Err())
	}
	if len(todo.projects)+len(todo.files)+len(todo.hosts) > 0 {
		res, err := sendFiles(ctx, env, hub, h, todo)
		if err != nil {
			return fmt.Errorf("%w (what was copied stays; running the same command again goes on)", err)
		}
		if res.SetAside != "" {
			fmt.Fprintf(env.Stdout, "The new hub held other versions of some files: they are there, in %s\n", res.SetAside)
		}
	}

	end = env.Progress().Phase("Checking the copy")
	var after hubState
	err = hub.call(ctx, env, moveStateOp, h.query(), &after)
	end()
	if err != nil {
		return err
	}
	left := h.missingIn(after)
	if len(left.mirrors) > 0 {
		fmt.Fprintf(env.Stdout, "The new hub keeps its own mirrors of origin in: %s (an edge refreshes them)\n", strings.Join(left.mirrors, ", "))
	}
	if problems := left.problems(failed, after); len(problems) > 0 {
		return fmt.Errorf("the copy is not complete:\n  %s\nNo branch was overwritten there. Solve them and run the same command again", strings.Join(problems, "\n  "))
	}
	fmt.Fprintf(env.Stdout, "\nCopied and checked: %d repos, %d projects, %d files.\n", len(h.repos), len(h.projects), len(h.files))
	return nil
}

// problems says, of what is still pending after a copy, what keeps it from being complete.
func (left pending) problems(failed map[string]error, after hubState) (problems []string) {
	for _, name := range left.repos {
		problem := "repo " + name + ": some branches or tags are different there"
		if err := failed[name]; err != nil {
			problem += ": " + err.Error()
		}
		problems = append(problems, problem)
	}
	for _, p := range left.projects {
		problems = append(problems, "project "+p.Name+": another revision is registered there")
	}
	for _, name := range left.files {
		if strings.HasPrefix(name, mailPrefix) && after.Files[name] == "" {
			continue // it arrived, and an edge already took it
		}
		problems = append(problems, "file "+name+" is different there")
	}
	if len(left.hosts) > 0 {
		problems = append(problems, "agent hosts missing there: "+strings.Join(left.hosts, ", "))
	}
	return problems
}

func printMove(env *module.Env, h holdings, todo pending, st hubState) {
	out := env.Stdout
	count := func(what string, left, total int) {
		if total > 0 {
			fmt.Fprintf(out, "  %-12s %d, of which %d to copy\n", what, total, left)
		}
	}
	fmt.Fprintln(out, "\nWhat this hub holds:")
	count("repos", len(todo.repos)+len(todo.mirrors), len(h.repos))
	count("projects", len(todo.projects), len(h.projects))
	count("files", len(todo.files), len(h.files))
	count("agent hosts", len(todo.hosts), len(h.hosts))
	for _, p := range h.projects {
		for _, rel := range slices.Sorted(maps.Keys(p.Values)) {
			fmt.Fprintf(out, "\n%s: its PRIVATE values (%s) go too.\n", p.Name, rel)
		}
		if len(p.Folders) > 0 {
			fmt.Fprintln(out, "They name these folders of this machine, which are copied; the values there point to the copy:")
			for _, f := range p.Folders {
				fmt.Fprintf(out, "  %s  %s  (%d files, %s)\n", f.Key, f.Path, f.Files, progress.Bytes(f.Bytes))
			}
		}
		for _, note := range p.Notes {
			fmt.Fprintf(out, "  %s\n", note)
		}
	}
	var changed []string
	for _, name := range todo.files {
		if st.Files[name] != "" {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		more := ""
		if n := len(changed) - 10; n > 0 {
			changed, more = changed[:10], fmt.Sprintf("\n  and %d more", n)
		}
		fmt.Fprintf(out, "\nThe new hub holds other versions of these files. This hub's replace them, and theirs are set aside there:\n  %s%s\n", strings.Join(changed, "\n  "), more)
	}
	if len(st.Missing) > 0 {
		fmt.Fprintln(out, "\nThe new hub lacks, to build these projects:")
		for _, m := range st.Missing {
			fmt.Fprintf(out, "  %s\n", m)
		}
	}
	fmt.Fprintln(out, "\nNot copied: waiting mailbox items (-finish takes them), containers, images, volumes, SSH keys and Maven's settings.xml.")
}
