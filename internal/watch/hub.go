package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// OutboxItem is what the hub knows about an item of its outbox.
type OutboxItem struct {
	ID, Kind, Name string
	Size           int64
	// From, To and TakenBy address it in the shared mailbox (mailbox.Item): an edge hears only of what is for it.
	From        string
	To, TakenBy []string
}

// forEdge reports whether the item is for the edge (always, for an item the hub left without the shared mailbox).
func (it OutboxItem) forEdge(edgeID string) bool {
	return mailbox.Item{From: it.From, To: it.To, TakenBy: it.TakenBy}.For(edgeID)
}

// Source is the watched hub state. The real implementation looks at files (FSSource); tests use a fake one.
type Source interface {
	Binary() (sha256, version string, err error) // binary published for the edges
	Outbox() ([]OutboxItem, error)               // nil when there is no outbox: its folder may be on its way to another home
	FinishedJobs() (map[string]string, error)    // id -> exit code
	Heads() (map[string]string, error)           // bridge branch tips: HeadKey(repo, branch) -> commit
}

// Handler serves the Watch frame on the hub: one watch session per connected edge, alive while the edge listens.
type Handler struct {
	Source     Source
	StateDir   string        // <hub home>/watch: one file per edge (listed by 'gitsi edges')
	HubVersion string        // announced in the hello notice
	Poll       time.Duration // how often the state is checked (2 s)
	Ping       time.Duration // how often the heartbeat is sent (30 s)
	Now        func() time.Time
	// Seen is told who opened a session, once its identity is valid (nil: nobody).
	Seen func(Request)
	// Beat runs with each heartbeat, on the session's own goroutine: the hub has no other process that lasts (nil: nothing). It
	// returns false when this machine is no longer the hub: the session ends, and the edge learns on connecting where the hub is.
	Beat func() bool
	// Reserves are the machines that may become the hub, except the one with that identity (nil: this hub introduces none).
	Reserves func(but string) ([]machines.Machine, error)

	// Clip is the hub's clipboard slot; nil when this hub cannot share a clipboard at all.
	Clip *clip.Slot
	// ClipAllowed reports, at each use, whether the hub's clip policy is on (nil: always). It is checked live, not when the
	// session opens: an edge that connected before the policy was turned on shares the clipboard as soon as it is, without
	// reconnecting (a healthy session may last days).
	ClipAllowed func() bool
	ClipMax     int64         // the largest item the hub accepts from an edge
	ClipPoll    time.Duration // how often the slot is checked (100 ms, a file date: a copy should arrive almost at once)
}

// Handles implements hub.Router.
func (h *Handler) Handles(k proto.Kind) bool { return k == proto.KindWatch }

// TakesOver implements hub.SessionHandler: a watch session lasts while the edge listens and carries its clipboard items.
func (h *Handler) TakesOver(k proto.Kind) bool { return k == proto.KindWatch }

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// EdgeState is what the hub keeps about each listening edge (shown by 'gitsi edges').
type EdgeState struct {
	Edge      string    `json:"edge"`
	User      string    `json:"user"`
	Version   string    `json:"version"`
	Reactions []string  `json:"reactions"`
	Since     time.Time `json:"since"`
	LastPing  time.Time `json:"last_ping"`
	Connected bool      `json:"connected"`
}

// Handle implements hub.Handler: a session that does not read what the edge sends (no clipboard from the edge).
func (h *Handler) Handle(ctx context.Context, f proto.Frame, w io.Writer) error {
	return h.HandleSession(ctx, f, nil, w)
}

// inbound is what the edge sent inside the session: a clipboard item (or why it was refused), or the end of the channel.
type inbound struct {
	it   clip.Item
	data []byte
	err  error
}

// validate refuses a request whose values the hub would otherwise keep and show: the only guard on what a paired edge sends here.
func (req Request) validate() error {
	if !ValidIdentity(req.Edge) || !ValidIdentity(req.User) || len(req.Version) > 80 || len(req.Reactions) > 10 {
		return errors.New("invalid Watch: invalid edge identity")
	}
	for _, r := range req.Reactions {
		if !ValidIdentity(r) {
			return errors.New("invalid Watch: invalid reaction")
		}
	}
	return nil
}

// intervals are how often a session looks for news, pings and checks the clipboard, with their defaults.
func (h *Handler) intervals() (poll, ping, clipPoll time.Duration) {
	poll, ping, clipPoll = h.Poll, h.Ping, h.ClipPoll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	if ping <= 0 {
		ping = 30 * time.Second
	}
	if clipPoll <= 0 {
		clipPoll = 100 * time.Millisecond
	}
	return poll, ping, clipPoll
}

// session is one edge's watch: what it already knows, so it is told each thing once. It writes to w only from HandleSession's
// goroutine.
type session struct {
	h          *Handler
	req        Request
	w          io.Writer
	edgeID     string
	since      time.Time
	lastClip   string // the last slot item this session dealt with (delivered, skipped or stored from this edge)
	announced  string
	seenNotice map[string]bool
	seenOutbox map[string]bool
	seenJobs   map[string]bool
	seenHeads  map[string]string
	reserves   *[]machines.Machine // the last list sent; nil: none yet
}

func (h *Handler) newSession(req Request, w io.Writer) *session {
	s := &session{h: h, req: req, w: w, edgeID: req.User + "@" + req.Edge,
		since:    h.now().Add(-time.Duration(max(req.ClipAgeMS, 0)) * time.Millisecond),
		lastClip: req.ClipSeen, announced: req.Announced, seenNotice: map[string]bool{},
		seenOutbox: set(req.Outbox), seenJobs: set(req.Jobs), seenHeads: map[string]string{}}
	for k, c := range req.Heads {
		s.seenHeads[k] = c
	}
	if h.Seen != nil {
		h.Seen(req)
	}
	s.notices() // the ones from before this session are not news
	return s
}

func (s *session) send(e Event) error {
	e.Time = s.h.now()
	return proto.WriteJSON(s.w, proto.KindEvent, e)
}

// checkClip sends the hub's clipboard item when it is news to this edge.
func (s *session) checkClip() error {
	if !s.h.clipAllowed() {
		return nil
	}
	cur, ok := s.h.Clip.Current(s.h.now())
	if !ok || cur.ID == s.lastClip {
		return nil
	}
	if cur.Origin == s.edgeID || !cur.Time.After(s.since) {
		s.lastClip = cur.ID // its own copy, or one made before this edge's watch started: not news
		return nil
	}
	if s.req.ClipMax > 0 && cur.Size > s.req.ClipMax {
		s.lastClip = cur.ID
		return s.send(Event{Type: EvClipRefused, ID: cur.ID, Detail: fit(fmt.Sprintf("the hub's copy (%s) is larger than this edge accepts (clip.max_size_mb)", cur.Describe()), maxDetail)})
	}
	data, err := s.h.Clip.Data(cur)
	if err != nil {
		return nil // replaced in the meantime: the next check sees the newer one
	}
	s.lastClip = cur.ID
	return clip.WriteItem(s.w, cur, data)
}

// store puts what the edge sent in the hub's clipboard slot and tells the edge how it went.
func (s *session) store(m inbound) error {
	if m.err != nil {
		return s.send(Event{Type: EvClipRefused, ID: m.it.ID, Detail: fit(m.err.Error(), maxDetail)})
	}
	if !s.h.clipAllowed() {
		return s.send(Event{Type: EvClipRefused, ID: m.it.ID, Detail: errClipOff})
	}
	m.it.Origin, m.it.Time = s.edgeID, s.h.now() // the hub decides both: an edge cannot pose as another or make an item outlive TTL
	if err := s.h.Clip.Put(m.it, m.data); err != nil {
		return s.send(Event{Type: EvClipRefused, ID: m.it.ID, Detail: fit("the hub could not store it: "+err.Error(), maxDetail)})
	}
	s.lastClip = m.it.ID
	return s.send(Event{Type: EvClipStored, ID: m.it.ID})
}

// baseline is the first contact: what already exists is not news.
func (s *session) baseline() error {
	items, oerr := s.h.Source.Outbox()
	jobs, jerr := s.h.Source.FinishedJobs()
	heads, herr := s.heads()
	if err := errors.Join(oerr, jerr, herr); err != nil {
		return err // what is not read now would be news later: the edge asks again
	}
	s.seenHeads = heads
	for _, it := range items {
		if it.forEdge(s.edgeID) {
			s.seenOutbox[it.ID] = true
		}
	}
	for id := range jobs {
		s.seenJobs[id] = true
	}
	return s.known()
}

// known tells the edge what it has been told of, without what is gone: that is what it brings to its next session.
func (s *session) known() error {
	jobs, err := s.h.Source.FinishedJobs()
	if err != nil {
		return nil // it keeps what it has
	}
	if len(jobs) == 0 { // rather a home that has just changed, whose folders are on their way
		jobs = nil
	}
	maps.DeleteFunc(s.seenJobs, func(id string, _ bool) bool { _, there := jobs[id]; return jobs != nil && !there })
	b := Event{Type: EvBaseline, Heads: map[string]string{}, Outbox: slices.Sorted(maps.Keys(s.seenOutbox)), Jobs: slices.Sorted(maps.Keys(s.seenJobs))}
	for k, c := range s.seenHeads {
		if repo, branch, _ := strings.Cut(k, "/"); validHead(repo, branch, c) {
			b.Heads[k] = c
		}
	}
	return s.send(b)
}

// heads are the branch tips this edge understands.
func (s *session) heads() (map[string]string, error) {
	heads, err := s.h.Source.Heads()
	if err != nil || s.req.AnyBranch {
		return heads, err
	}
	heads = maps.Clone(heads)
	maps.DeleteFunc(heads, func(k, _ string) bool {
		_, branch, _ := strings.Cut(k, "/")
		return !oldBranchRe.MatchString(branch)
	})
	return heads, nil
}

// notices are the ones posted for this edge since the last call.
func (s *session) notices() []Event {
	if s.h.StateDir == "" {
		return nil
	}
	return noticesFor(filepath.Join(s.h.StateDir, "notices"), s.edgeID, s.seenNotice)
}

// checkReserves introduces the machines that may become the hub. An empty list is sent too: the edge may keep one from before.
func (s *session) checkReserves() error {
	if s.h.Reserves == nil {
		return nil
	}
	list, err := s.h.Reserves(s.req.ID)
	if err != nil || s.reserves != nil && reflect.DeepEqual(*s.reserves, list) {
		return nil // one that cannot be read now is not "none"
	}
	s.reserves = &list
	return s.send(Event{Type: EvReserves, Reserves: list})
}

// check tells the edge what changed since the last time.
func (s *session) check() error {
	if err := s.checkReserves(); err != nil {
		return err
	}
	for _, e := range s.notices() {
		if err := s.send(e); err != nil {
			return err
		}
	}
	if sha, ver, err := s.h.Source.Binary(); err == nil && sha != "" && sha != s.req.SHA256 && sha != s.announced {
		if err := s.send(Event{Type: EvUpdate, SHA256: sha, Version: ver}); err != nil {
			return err
		}
		s.announced = sha
	}
	if items, err := s.h.Source.Outbox(); err == nil {
		there := map[string]bool{}
		for _, it := range items {
			if !it.forEdge(s.edgeID) {
				continue
			}
			there[it.ID] = true
			if !s.seenOutbox[it.ID] {
				if err := s.send(Event{Type: EvOutbox, ID: it.ID, Kind: it.Kind, Name: it.Name, Size: it.Size}); err != nil {
					return err
				}
				s.seenOutbox[it.ID] = true
			}
		}
		// one that left may come back with the same id: the same thing sent again
		if items != nil {
			maps.DeleteFunc(s.seenOutbox, func(id string, _ bool) bool { return !there[id] })
		}
	}
	if jobs, err := s.h.Source.FinishedJobs(); err == nil {
		ids := make([]string, 0, len(jobs))
		for id := range jobs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if !s.seenJobs[id] {
				if err := s.send(Event{Type: EvJobDone, ID: id, Exit: jobs[id]}); err != nil {
					return err
				}
				s.seenJobs[id] = true
			}
		}
	}
	if heads, err := s.heads(); err == nil {
		keys := make([]string, 0, len(heads))
		for k := range heads {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s.seenHeads[k] == heads[k] {
				continue
			}
			repo, branch, _ := strings.Cut(k, "/")
			if err := s.send(Event{Type: EvRepo, Repo: repo, Branch: branch, Commit: heads[k]}); err != nil {
				return err
			}
			s.seenHeads[k] = heads[k]
		}
	}
	return nil
}

// HandleSession implements hub.SessionHandler. It does not return while the edge listens: it ends when the context is cancelled,
// the edge closes the channel or a write fails. Only this goroutine writes to w: notices, heartbeats and clipboard items never
// interleave.
func (h *Handler) HandleSession(ctx context.Context, f proto.Frame, r io.Reader, w io.Writer) error {
	var req Request
	if err := json.Unmarshal(f.Payload, &req); err != nil {
		return fmt.Errorf("invalid Watch: %w", err)
	}
	if err := req.validate(); err != nil {
		return err
	}
	s := h.newSession(req, w) // before the edge shows as connected: a notice posted from then on is for this session
	st := EdgeState{Edge: req.Edge, User: req.User, Version: req.Version, Reactions: req.Reactions, Since: h.now(), LastPing: h.now(), Connected: true}
	h.saveState(st)
	defer func() {
		if last, err := h.lastState(st); err != nil || !last.Since.After(st.Since) { // otherwise the edge is back in another session
			st.Connected = false
			h.saveState(st)
		}
	}()

	if err := s.send(Event{Type: EvHello, Version: h.HubVersion}); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in := make(chan inbound, 1)
	clipOn := req.Clip && h.Clip != nil
	if r != nil {
		go h.read(ctx, r, clipOn, in)
	}
	if req.First {
		if err := s.baseline(); err != nil {
			return err
		}
	}
	poll, ping, clipPoll := h.intervals()
	if err := s.check(); err != nil {
		return err
	}
	if !req.First {
		if err := s.known(); err != nil {
			return err
		}
	}
	tp, tk := time.NewTicker(poll), time.NewTicker(ping)
	defer tp.Stop()
	defer tk.Stop()
	var clipTick <-chan time.Time
	if clipOn {
		tc := time.NewTicker(clipPoll)
		defer tc.Stop()
		clipTick = tc.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-in:
			if m.err != nil && !errors.Is(m.err, clip.ErrRefused) {
				return nil // the edge closed the channel (it left) or broke the protocol: the session is over
			}
			if err := s.store(m); err != nil {
				return err
			}
		case <-clipTick:
			if err := s.checkClip(); err != nil {
				return err
			}
		case <-tp.C:
			if err := s.check(); err != nil {
				return err
			}
		case <-tk.C:
			if h.Beat != nil && !h.Beat() {
				return nil
			}
			if err := proto.WriteFrame(w, proto.Frame{Kind: proto.KindPing}); err != nil {
				return err
			}
			st.LastPing = h.now()
			if last, err := h.lastState(st); err != nil || !last.Since.After(st.Since) {
				h.saveState(st)
			}
		}
	}
}

// errClipOff explains a refusal while the hub's clip policy is off.
const errClipOff = "the hub does not share its clipboard (on the hub: gitsi policy set clip on)"

func (h *Handler) clipAllowed() bool { return h.ClipAllowed == nil || h.ClipAllowed() }

// read receives what the edge sends inside the session. Only clipboard items are expected; anything else is ignored. A refused item
// is passed on (the edge is told why) and reading goes on: ReadItem already drained its content.
func (h *Handler) read(ctx context.Context, r io.Reader, clipOn bool, in chan<- inbound) {
	limit := h.ClipMax
	if !clipOn {
		limit = -1 // nothing is accepted, but the content is still drained so the channel stays in sync
	}
	for {
		f, err := proto.ReadFrame(r)
		if err == nil && f.Kind != proto.KindClip {
			continue
		}
		var m inbound
		if err != nil {
			m.err = err
		} else {
			m.it, m.data, m.err = clip.ReadItem(f, r, limit)
			if !clipOn && errors.Is(m.err, clip.ErrRefused) {
				m.err = fmt.Errorf("%w: %s", clip.ErrRefused, errClipOff)
			}
		}
		select {
		case in <- m:
		case <-ctx.Done():
			return
		}
		if m.err != nil && !errors.Is(m.err, clip.ErrRefused) {
			return
		}
	}
}

func (h *Handler) saveState(st EdgeState) {
	if h.StateDir == "" {
		return
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	_ = fsx.WriteFileAtomic(h.stateFile(st), b, 0o600)
}

func (h *Handler) stateFile(st EdgeState) string {
	return filepath.Join(h.StateDir, st.User+"@"+st.Edge+".json")
}

// lastState is the one saved for st's edge, by this session or another.
func (h *Handler) lastState(st EdgeState) (last EdgeState, err error) {
	b, err := fsx.ReadFileRetry(h.stateFile(st))
	if err == nil {
		err = json.Unmarshal(b, &last)
	}
	return last, err
}

// Edges reads the state of the edges that have listened to this hub. One without a recent heartbeat shows as disconnected even if
// its file says otherwise (the session died without closing it).
func Edges(dir string, now time.Time, stale time.Duration) ([]EdgeState, error) {
	m, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []EdgeState
	for _, p := range m {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var st EdgeState
		if json.Unmarshal(b, &st) != nil || !ValidIdentity(st.Edge) || !ValidIdentity(st.User) {
			continue
		}
		if st.Connected && now.Sub(st.LastPing) > stale {
			st.Connected = false
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User+out[i].Edge < out[j].User+out[j].Edge })
	return out, nil
}

func set(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}
