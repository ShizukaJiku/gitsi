package watch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// maxSeen caps how many ids the edge remembers. The hub drops the ones that are gone at each connection: fewer than there may be
// would be announced again.
const maxSeen = 10000

// state is what the edge remembers between sessions (~/.gitsi/watch-state.json) to tell the hub what it already knows.
type state struct {
	Announced string   `json:"announced"`
	Outbox    []string `json:"outbox"`
	Jobs      []string `json:"jobs"`
	Tried     string   `json:"tried,omitempty"` // last version (hash) it tried to install on its own: once per version
	// Heads are the bridge branch tips already notified. A state without them asks for a baseline (what exists is not news).
	Heads map[string]string `json:"heads"`
	Hub   string            `json:"hub,omitempty"` // Client.Hub of the hub all this is about
	// Pending are the notices already given whose reaction is still to run: the next watch asks for them again.
	Pending []Event `json:"pending,omitempty"`
}

// ErrRestart is returned by Run when a reaction asks to restart watch (a new gitsi version was installed).
var ErrRestart = errors.New("watch must restart with the new binary")

// Client is the edge side of watch: it opens the session, listens and reconnects on its own.
type Client struct {
	// Dial opens a negotiated session with the hub (with the Cap capability). close ends it.
	Dial func(ctx context.Context) (rw io.ReadWriter, close func(), err error)
	// Fatal says whether a Dial error cannot be fixed by retrying (configuration, key, hub without watch): it stops.
	Fatal     func(error) bool
	Identity  Request // Edge, User, Version, SHA256, Reactions; the client sets the rest
	StatePath string
	Out       io.Writer
	Audit     func(action, detail string)
	Now       func() time.Time
	Dead      time.Duration   // with no news from the hub for this long, the session is considered dead (75 s)
	Backoff   []time.Duration // waits between retries (5 s ... 5 min)
	// Stable: a session that lasted at least this long starts the wait sequence over (1 min)
	Stable time.Duration
	// React runs the automatic reactions (new version, outbox item, changed branch) after showing the notice. It returns true when
	// watch must restart. nil: notify only. A new version is tried only once, even if it fails.
	React func(ctx context.Context, e Event) (restart bool)

	// Reserves keeps the machines the hub says may become the hub, and returns what changed, to tell the user. Optional.
	Reserves func([]machines.Machine) ([]string, error)

	// Quit is how the user stops watch, shown when it connects ("Ctrl+C to quit." when empty).
	Quit string
	// Hub tells one hub from another, wherever each is: what this edge knows of one says nothing of the other.
	Hub string
	// AutoUpdate says whether React installs a new version now; nil: always.
	AutoUpdate func() bool
	// State is told when a session starts listening (true) and when it ends (false): the tray shows it. Optional.
	State func(connected bool)

	// The shared clipboard (docs/CLIP.md). Clip says, before each session, whether to ask for it (the policy is on and the hub
	// offers it); nil: never. OnClip receives each item the hub delivers. ClipMax is the largest item accepted.
	Clip    func() bool
	OnClip  func(ctx context.Context, it clip.Item, data []byte)
	ClipMax int64

	once     sync.Once
	started  time.Time
	out      chan clipSend
	clipLive atomic.Bool        // a session that carries the clipboard is open
	unsaved  []machines.Machine // the ones Reserves could not save: tried again with each ping
	clipSeen string             // the last item received (only the session goroutine touches it)

	// Reactions run one after another apart from the session, which goes on meanwhile (a long one would stop the shared clipboard).
	mu        sync.Mutex
	queue     []Event       // still to react to; the first one may be running
	reacting  bool          // a goroutine works through queue
	away      bool          // no session with the hub: the reactions, which need it, wait
	installed bool          // a reaction asked to restart: once the queue is empty
	idle      chan struct{} // told when that happens
	reactions sync.WaitGroup
}

// clipSend is a clipboard item waiting to go out in the open session, and where to say how it went.
type clipSend struct {
	it   clip.Item
	data []byte
	done chan error
}

// ErrNoClip is returned by SendClip when no session that carries the clipboard is open.
var ErrNoClip = errors.New("not connected to a hub that shares its clipboard (watch keeps retrying)")

func (c *Client) init() {
	c.once.Do(func() {
		c.started = c.now()
		c.out = make(chan clipSend)
		c.idle = make(chan struct{}, 1)
	})
}

// connected says whether a session with the hub is open: the reactions left go on, or wait for the next one.
func (c *Client) connected(ctx context.Context, yes bool) {
	c.mu.Lock()
	c.away = !yes
	c.mu.Unlock()
	c.work(ctx)
}

// work runs the queued reactions, unless that is already going on.
func (c *Client) work(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reacting || c.away || len(c.queue) == 0 {
		return
	}
	c.reacting = true
	c.reactions.Go(func() {
		for {
			c.mu.Lock()
			if len(c.queue) == 0 || c.away || ctx.Err() != nil {
				c.reacting = false
				if c.installed {
					select {
					case c.idle <- struct{}{}:
					default:
					}
				}
				c.mu.Unlock()
				return
			}
			next := c.queue[0]
			if next.Type == EvUpdate { // tried once, however it ends
				c.reacted()
			}
			c.mu.Unlock()
			restart := c.React(ctx, next)
			c.mu.Lock()
			c.installed = c.installed || restart
			if ctx.Err() == nil && next.Type != EvUpdate { // cut short, it is still to do
				c.reacted()
			}
			c.mu.Unlock()
		}
	})
}

// reacted takes the first event off the queue, also in the saved state. c.mu is held.
func (c *Client) reacted() {
	c.queue = c.queue[1:]
	var st state
	if b, err := fsx.ReadFileRetry(c.StatePath); err == nil && json.Unmarshal(b, &st) == nil {
		c.write(st)
	}
}

// mustRestart says whether a new version was installed and no reaction is running.
func (c *Client) mustRestart() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.installed && !c.reacting
}

// unreact takes what the last watch left without its reaction, however it ended, out of the state: the hub announces it again.
func (c *Client) unreact() {
	c.queue = nil
	st, first := c.load()
	if first || len(st.Pending) == 0 {
		return
	}
	for _, e := range st.Pending {
		switch e.Type {
		case EvOutbox:
			st.Outbox = slices.DeleteFunc(st.Outbox, func(id string) bool { return id == e.ID })
		case EvRepo:
			delete(st.Heads, HeadKey(e.Repo, e.Branch))
		case EvJobDone:
			st.Jobs = slices.DeleteFunc(st.Jobs, func(id string) bool { return id == e.ID })
		case EvUpdate:
			if st.Announced == e.SHA256 {
				st.Announced = ""
			}
			if st.Tried == e.SHA256 {
				st.Tried = ""
			}
		}
	}
	c.save(st)
}

// SendClip sends a clipboard item in the open session and waits until the hub confirms it stored it (or says why not).
func (c *Client) SendClip(ctx context.Context, it clip.Item, data []byte) error {
	c.init()
	if !c.clipLive.Load() {
		return ErrNoClip
	}
	req := clipSend{it: it, data: data, done: make(chan error, 1)}
	select {
	case c.out <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second): // the session ended in the meantime, or is stuck
		return ErrNoClip
	}
	select {
	case err := <-req.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Minute):
		return errors.New("the hub did not confirm the clipboard item")
	}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) printf(format string, a ...any) {
	fmt.Fprintf(c.Out, "[%s] %s\n", c.now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

func (c *Client) audit(action, detail string) {
	if c.Audit != nil {
		c.Audit(action, detail)
	}
}

// Run listens until the context is cancelled (Ctrl+C). It returns an error only when retrying makes no sense.
func (c *Client) Run(ctx context.Context) error {
	c.init()
	c.unreact()
	c.away = true
	defer c.reactions.Wait()
	backoff := c.Backoff
	if len(backoff) == 0 {
		backoff = []time.Duration{5 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}
	}
	stable := c.Stable
	if stable <= 0 {
		stable = time.Minute
	}
	attempt := 0
	for {
		start := c.now()
		err := c.session(ctx)
		if errors.Is(err, ErrRestart) {
			return err
		}
		if ctx.Err() != nil {
			c.printf("watch stopped.")
			return nil
		}
		if c.Fatal != nil && c.Fatal(err) {
			return err
		}
		if c.now().Sub(start) >= stable {
			attempt = 0
		}
		wait := backoff[min(attempt, len(backoff)-1)]
		attempt++
		c.printf("no connection to the hub: %v. Retrying in %s.", err, wait)
		c.audit("watch.disconnect", err.Error())
		select {
		case <-ctx.Done():
			c.printf("watch stopped.")
			return nil
		case <-c.idle:
			if c.mustRestart() {
				return ErrRestart
			}
		case <-time.After(wait):
		}
	}
}

type frameOrErr struct {
	f   proto.Frame
	err error
	// a clipboard item (f is its header), already read and verified; clipErr says why it was refused
	it      clip.Item
	data    []byte
	clipErr error
}

func (c *Client) session(ctx context.Context) error {
	rw, closeFn, err := c.Dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()

	st, first := c.load()
	req := c.Identity
	req.Announced, req.Outbox, req.Jobs, req.Heads, req.First = st.Announced, st.Outbox, st.Jobs, st.Heads, first
	req.AnyBranch = true
	if c.Clip != nil && c.Clip() {
		req.Clip, req.ClipAgeMS, req.ClipSeen, req.ClipMax = true, c.now().Sub(c.started).Milliseconds(), c.clipSeen, c.ClipMax
	}
	if err := proto.WriteJSON(rw, proto.KindWatch, req); err != nil {
		return err
	}
	pending := map[string]chan error{} // items sent, waiting for the hub's answer
	defer func() {
		c.clipLive.Store(false)
		c.connected(ctx, false)
		for _, done := range pending {
			done <- errors.New("the session with the hub ended before it confirmed the item")
		}
		if c.State != nil {
			c.State(false)
		}
	}()
	c.clipLive.Store(req.Clip)
	var out chan clipSend
	if req.Clip {
		out = c.out
	}

	frames := make(chan frameOrErr, 1)
	gone := make(chan struct{}) // this session is over: the reader must not wait for anyone to take its frame
	defer close(gone)
	go func() {
		for {
			f, err := proto.ReadFrame(rw)
			fe := frameOrErr{f: f, err: err}
			if err == nil && f.Kind == proto.KindClip {
				fe.it, fe.data, fe.clipErr = clip.ReadItem(f, rw, c.ClipMax)
				if fe.clipErr != nil && !errors.Is(fe.clipErr, clip.ErrRefused) {
					fe.err = fe.clipErr // the channel broke halfway through the item
				}
			}
			select {
			case frames <- fe:
			case <-gone:
				return
			}
			if fe.err != nil {
				return
			}
		}
	}()
	dead := c.Dead
	if dead <= 0 {
		dead = 75 * time.Second
	}
	timer := time.NewTimer(dead)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("no news from the hub in %s", dead)
		case <-c.idle:
			if c.mustRestart() { // otherwise something else arrived meanwhile: it is told again
				return ErrRestart
			}
		case req := <-out:
			if err := clip.WriteItem(rw, req.it, req.data); err != nil {
				req.done <- err
				return err
			}
			pending[req.it.ID] = req.done
		case fe := <-frames:
			if fe.err != nil {
				if errors.Is(fe.err, io.EOF) {
					return errors.New("the hub closed the session")
				}
				return fe.err
			}
			if !timer.Stop() {
				<-timer.C
			}
			timer.Reset(dead)
			switch fe.f.Kind {
			case proto.KindPing:
				if c.unsaved != nil {
					c.saveReserves(c.unsaved)
				}
				// automatic updates were turned on after this version was announced
				if c.AutoUpdate != nil && c.AutoUpdate() && st.Announced != "" && st.Announced != st.Tried && st.Announced != req.SHA256 {
					c.handle(ctx, Event{Type: EvUpdate, SHA256: st.Announced}, &st)
				}
			case proto.KindClip:
				if fe.clipErr != nil {
					c.printf("a clipboard item from the hub was refused: %v", fe.clipErr)
					continue
				}
				c.clipSeen = fe.it.ID
				if c.OnClip != nil {
					c.OnClip(ctx, fe.it, fe.data)
				}
			case proto.KindEvent:
				var e Event
				if json.Unmarshal(fe.f.Payload, &e) != nil || !e.Valid() {
					continue // unknown type or odd fields: ignored
				}
				switch e.Type {
				case EvClipStored, EvClipRefused:
					c.clipAnswer(e, pending)
					continue
				}
				if e.Type == EvHello {
					c.connected(ctx, true)
					if c.State != nil {
						c.State(true)
					}
				}
				c.handle(ctx, e, &st)
			case proto.KindError:
				return &proto.RemoteError{Message: string(fe.f.Payload)}
			}
		}
	}
}

// clipAnswer passes the hub's answer about a clipboard item to whoever sent it. A refusal of an item this edge did not send is the
// hub explaining why it did not deliver its own copy.
func (c *Client) clipAnswer(e Event, pending map[string]chan error) {
	done, ok := pending[e.ID]
	if !ok {
		if e.Type == EvClipRefused {
			c.printf("the hub's clipboard was not delivered: %s", Printable(e.Detail, 200))
		}
		return
	}
	delete(pending, e.ID)
	if e.Type == EvClipStored {
		done <- nil
		return
	}
	done <- errors.New(Printable(e.Detail, 200))
}

// handle shows the notice, saves the state and queues its reaction if any.
func (c *Client) handle(ctx context.Context, e Event, st *state) {
	switch e.Type {
	case EvHello:
		quit := c.Quit
		if quit == "" {
			quit = "Ctrl+C to quit."
		}
		c.printf("listening to the hub (gitsi %s). %s", Printable(e.Version, 80), quit)
		c.audit("watch.connect", e.Version)
		return
	case EvReserves:
		if c.Reserves != nil {
			c.saveReserves(e.Reserves)
		}
		return
	case EvBaseline:
		st.Outbox, st.Jobs, st.Heads = e.Outbox, e.Jobs, e.Heads
		if st.Heads == nil {
			st.Heads = map[string]string{}
		}
	case EvUpdate:
		ver := e.Version
		if ver == "" {
			ver = progress.ShortDigest(e.SHA256)
		}
		c.printf("a new gitsi version is on the hub: %s. To install it: gitsi update", Printable(ver, 80))
		st.Announced = e.SHA256
	case EvOutbox:
		c.printf("arrived in the outbox: %s (%s, %d bytes). To receive it: gitsi take %s", Printable(e.Name, 120), e.Kind, e.Size, e.ID)
		st.Outbox = appendCapped(st.Outbox, e.ID)
	case EvJobDone:
		c.printf("job %s finished (exit code %s). Output: gitsi job logs %s", e.ID, e.Exit, e.ID)
		st.Jobs = appendCapped(st.Jobs, e.ID)
	case EvDevstack:
		c.printf("devstack: %s is deployed on the hub", Printable(e.Name, 120))
	case EvDevstackFailed:
		c.printf("devstack: %s failed on the hub: %s", Printable(e.Name, 120), Printable(e.Detail, 280))
	case EvProxyLost:
		c.printf("the hub no longer has this edge's build proxy: run gitsi devstack proxy again")
	case EvRepo:
		c.printf("repo %s changed: branch %s is at %s. In the repo: gitsi sync", e.Repo, e.Branch, progress.ShortCommit(e.Commit))
		if st.Heads == nil {
			st.Heads = map[string]string{}
		}
		st.Heads[HeadKey(e.Repo, e.Branch)] = e.Commit
	}
	c.audit("watch.event", e.Type+" "+e.ID+e.SHA256)
	react := c.React != nil && (e.Type == EvOutbox || e.Type == EvJobDone || e.Type == EvRepo || e.Type == EvDevstack || e.Type == EvDevstackFailed || e.Type == EvProxyLost || (e.Type == EvUpdate && st.Tried != e.SHA256))
	if e.Type == EvUpdate && react && (c.AutoUpdate == nil || c.AutoUpdate()) {
		st.Tried = e.SHA256 // before trying: if it fails (or an antivirus removes the binary) it is not retried on its own
	}
	if react { // before saving that it was announced: a watch that is killed must not lose it
		c.mu.Lock()
		c.queue = append(c.queue, e)
		c.mu.Unlock()
	}
	c.save(*st)
	c.work(ctx)
}

// saveReserves keeps the machines that may become the hub, or remembers that it could not.
func (c *Client) saveReserves(list []machines.Machine) {
	news, err := c.Reserves(list)
	if err != nil && c.unsaved == nil {
		c.printf("the machines that may become the hub could not be saved: %v", err)
	}
	if c.unsaved = nil; err != nil {
		c.unsaved = append([]machines.Machine{}, list...) // an empty list is one too
	}
	if err != nil {
		return
	}
	for _, line := range news {
		c.printf("%s", Printable(line, 300))
		c.audit("hub.reserves", line)
	}
}

func appendCapped(ids []string, id string) []string {
	ids = append(ids, id)
	if len(ids) > maxSeen {
		ids = ids[len(ids)-maxSeen:]
	}
	return ids
}

// firstHub stands for no name: an edge that has not been paired since its configuration tells one hub from another.
const firstHub = "first"

func (c *Client) load() (state, bool) {
	var st state
	b, err := fsx.ReadFileRetry(c.StatePath)
	if err != nil || json.Unmarshal(b, &st) != nil {
		return state{Hub: c.Hub}, true // no state (or unreadable): ask for a baseline
	}
	if cmp.Or(st.Hub, firstHub) != cmp.Or(c.Hub, firstHub) { // version 5.3.0 and earlier saved none
		return state{Hub: c.Hub, Tried: st.Tried}, true
	}
	st.Hub = c.Hub
	return st, st.Heads == nil // a state without branch tips also asks for a baseline: existing branches are not news
}

func (c *Client) save(st state) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.write(st)
}

// write saves st with the queue as it is now. c.mu is held.
func (c *Client) write(st state) {
	if c.StatePath == "" {
		return
	}
	st.Pending = c.queue
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := fsx.WriteFileAtomic(c.StatePath, b, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not save watch's state: %v\n", err)
	}
}
