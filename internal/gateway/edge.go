package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/ident"
)

// heartbeat is how often each side of an edge session reports: the edge its targets, the hub the ones it uses.
const heartbeat = time.Second

type edgeSession struct {
	socket  net.Conn
	mux     *mux
	catalog map[string]offer
}

func (r *runtime) registerEdge(conn net.Conn, first message, credential string) {
	r.mu.Lock()
	valid, known := credential != "" && equal(r.state.Trusted[first.ID], credential), r.state.Trusted[first.ID] != ""
	r.mu.Unlock()
	if !valid {
		failure := "its key is not the one the hub trusts for edge " + first.ID
		if !known {
			failure = "the hub does not trust edge " + first.ID
		}
		_ = write(conn, message{Type: "result", Failure: failure})
		return
	}
	conn.SetDeadline(time.Now().Add(12 * time.Second))
	if err := write(conn, message{Type: "ready"}); err != nil {
		return
	}
	conn.SetWriteDeadline(time.Time{})
	peer := &edgeSession{socket: conn, mux: newMux(conn)}
	r.mu.Lock()
	// The trust may have changed while the greeting was written.
	if !equal(r.state.Trusted[first.ID], credential) {
		r.mu.Unlock()
		return
	}
	if old := r.edges[first.ID]; old != nil {
		old.socket.Close()
	}
	r.edges[first.ID] = peer
	if strings.Contains(first.Edge, "@") && ident.Named(first.Edge) {
		if r.edgeNames == nil {
			r.edgeNames = map[string]string{}
		}
		r.edgeNames[first.ID] = first.Edge
	}
	r.mu.Unlock()
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.edges[first.ID] == peer {
			delete(r.edges, first.ID)
			r.noteOffers(first.ID, nil, time.Now()) // what it offered, it served until now
		}
	}()
	r.start(func() {
		every(ctx, func() bool {
			r.mu.Lock()
			names := r.references(first.ID)
			r.mu.Unlock()
			return peer.mux.send(message{Type: "state", References: names}) == nil
		})
		conn.Close()
	})
	_ = peer.mux.run(func() { conn.SetReadDeadline(time.Now().Add(12 * time.Second)) }, func(m message) error {
		switch m.Type {
		case "catalog":
			if !validCatalog(m.Catalog) {
				return errors.New("invalid gateway catalog")
			}
			r.mu.Lock()
			peer.catalog = m.Catalog
			r.noteOffers(first.ID, m.Catalog, time.Now())
			r.mu.Unlock()
		default:
			if !peer.mux.answered(m) {
				return errors.New("invalid gateway message from the edge")
			}
		}
		return nil
	})
}

// every runs report now and then at each heartbeat, until it returns false or ctx ends.
func every(ctx context.Context, report func() bool) {
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for ctx.Err() == nil && report() {
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

func validCatalog(catalog map[string]offer) bool {
	if len(catalog) > maxEntries {
		return false
	}
	for name, item := range catalog {
		if !identifier.MatchString(name) || !identifier.MatchString(item.Consumer) || len(item.Revisions) > 1024 {
			return false
		}
		for _, rev := range item.Revisions {
			if rev == 0 {
				return false
			}
		}
	}
	return true
}

// noteOffers records, from an edge's catalog, since when it offers each target and when it last did, so status can say which
// edge serves a destination and since when, or until when one did. The caller holds r.mu.
func (r *runtime) noteOffers(edge string, catalog map[string]offer, now time.Time) {
	if r.servedSince == nil {
		r.servedSince, r.lastServed = map[string]time.Time{}, map[string]time.Time{}
	}
	prefix := edge + "/"
	for key := range r.servedSince {
		if target, ok := strings.CutPrefix(key, prefix); ok {
			if _, still := catalog[target]; !still {
				delete(r.servedSince, key)
			}
		}
	}
	for target := range catalog {
		key := prefix + target
		if _, ok := r.servedSince[key]; !ok {
			r.servedSince[key] = now
		}
		r.lastServed[key] = now
	}
}

func (r *runtime) ready(dest endpoint, consumer string) bool {
	session := r.edges[dest.Edge]
	if session == nil {
		return false
	}
	item := session.catalog[dest.Target]
	return item.Consumer == consumer && slices.Contains(item.Revisions, dest.Revision)
}

func (r *runtime) open(ctx context.Context, dest endpoint, consumer, id string, probe bool) (*stream, error) {
	r.mu.Lock()
	peer := r.edges[dest.Edge]
	ready := r.ready(dest, consumer)
	r.mu.Unlock()
	if !ready {
		return nil, errors.New("edge disconnected or target revision unavailable")
	}
	return peer.mux.dial(ctx, openRequest{id, dest.Target, dest.Revision, consumer, probe})
}

func (r *runtime) catalog() map[string]offer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.offers()
}

func (r *runtime) offers() map[string]offer {
	offers := make(map[string]offer)
	for name := range r.state.active().Targets {
		offers[name] = r.offer(name)
	}
	return offers
}

func (r *runtime) offer(name string) offer {
	revisions, _ := r.state.offered(name)
	return offer{Consumer: r.state.active().Targets[name].Consumer, Revisions: revisions}
}

// The waits between connections: the first one, what an unreachable hub grows to, what a refusal grows to (it does not change on
// its own) and how long a session must have lasted to start over.
const (
	firstRetry    = 2 * time.Second
	maxRetry      = 30 * time.Second
	maxRefused    = 2 * time.Minute
	stableSession = 30 * time.Second
)

// pause waits between connections. A variable for tests.
var pause = func(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// nextWait doubles the previous wait (zero: there was none), up to the limit of what failed.
func nextWait(previous time.Duration, refused bool) time.Duration {
	limit := maxRetry
	if refused {
		limit = maxRefused
	}
	return min(max(previous*2, firstRetry), limit)
}

func (r *runtime) edgeLoop(dial DialHub) {
	var wait time.Duration
	for r.ctx.Err() == nil {
		if !r.allowed() {
			r.setEdgeStatus(false, "gateway policy is disabled")
			wait = 0
			pause(r.ctx, firstRetry) // nothing goes out while it is off
			continue
		}
		r.setEdgeStatus(false, "connecting")
		refused := false
		conn, err := dial(r.ctx)
		if err == nil {
			started := time.Now()
			var status string
			status, refused = r.edgeSession(conn)
			conn.Close()
			r.setEdgeStatus(false, status)
			if !refused && time.Since(started) >= stableSession {
				wait = 0
			}
		} else {
			r.setEdgeStatus(false, "ssh connection or negotiation failed")
		}
		wait = nextWait(wait, refused)
		pause(r.ctx, wait)
	}
}

func (r *runtime) allowed() bool { return r.opts.Allowed == nil || r.opts.Allowed() }

func (r *runtime) setEdgeStatus(connected bool, status string) {
	r.mu.Lock()
	r.connected, r.edgeStatus = connected, status
	r.mu.Unlock()
}

// refusal is what the edge shows when the hub does not take it, with the command that fixes the usual cause (devstack trusts its
// own edges, in the project's gateway).
func refusal(o Options, reason string) string {
	text := "the hub did not accept this edge: " + strings.ToValidUTF8(reason[:min(len(reason), 300)], "")
	if strings.Contains(reason, "trust") && o.IdentityFile != "" && !strings.HasPrefix(o.ID, "ds-") {
		text += ". To trust it, from this edge: Get-Content '" + o.IdentityFile + ".pub' | gitsi run 'gitsi gateway edge trust " + o.ID + " -public-key-file -'"
	}
	return text
}

// edgeSession serves the hub's requests over one SSH session until it fails or the policy is disabled, which closes every
// connection it carries. It returns what to show and whether the hub refused this edge.
func (r *runtime) edgeSession(c *hubclient.Conn) (string, bool) {
	if !c.Has(Capability) {
		return "hub does not offer this version of the gateway; publish the same gitsi on both machines", true
	}
	reply, err := r.authenticateChannel(c, message{Type: "register", ID: r.opts.ID, Edge: r.opts.Who})
	if err != nil || reply.Type != "ready" {
		if reply.Failure == "" { // cut before an answer, which says nothing about this edge
			return "could not register with the hub's gateway: " + strings.ToValidUTF8(cmp.Or(err, errors.New("unexpected reply")).Error(), ""), false
		}
		return refusal(r.opts, reply.Failure), true
	}
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		clear(r.unused)
	}()
	r.setEdgeStatus(true, "connected")
	m := newMux(c.RW)
	r.start(func() {
		every(ctx, func() bool { return r.allowed() && m.send(message{Type: "catalog", Catalog: r.catalog()}) == nil })
		stop()
	})
	silence := time.AfterFunc(10*time.Second, stop)
	defer silence.Stop()
	_ = m.run(func() { silence.Reset(10 * time.Second) }, func(msg message) error {
		switch {
		case msg.Type == "state":
			r.mu.Lock()
			defer r.mu.Unlock()
			r.noteReferences(msg.References, time.Now())
		case msg.Type == "open" && msg.Open != nil:
			s, request := m.add(msg.Stream), *msg.Open
			select {
			case r.slots <- struct{}{}:
				r.start(func() { defer func() { <-r.slots }(); r.openTarget(ctx, m, s, request) })
			default:
				r.start(func() { refuse(m, s) })
			}
		default:
			return errors.New("invalid gateway control message")
		}
		return nil
	})
	return "gateway session ended", false
}

func refuse(m *mux, s *stream) {
	_ = m.send(message{Type: "failed", Stream: s.id})
	_ = s.Close()
}

func (r *runtime) resolveTarget(request openRequest) (target, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.state.active().Targets[request.Target]
	dest := r.state.History[request.Revision].Targets[request.Target]
	if !identifier.MatchString(request.ID) || dest.Consumer != request.Consumer ||
		current.Consumer != request.Consumer || current.Address == "" || dest.Address == "" ||
		!slices.Contains(r.offer(request.Target).Revisions, request.Revision) {
		return target{}, errors.New("edge target, revision or consumer is not allowed")
	}
	return dest, nil
}

func (r *runtime) openTarget(session context.Context, m *mux, s *stream, request openRequest) {
	dest, err := r.resolveTarget(request)
	if err != nil || !r.allowed() {
		refuse(m, s)
		return
	}
	event := logEntry{ID: request.ID, Consumer: request.Consumer, Destination: dest.Address, Revision: request.Revision}
	finish := r.history.track(event)
	result := "failed"
	defer func() { finish(result) }()
	ctx, cancel := context.WithTimeout(session, 5*time.Second)
	socket, err := r.dialTarget(ctx, dest.Address)
	cancel()
	if err != nil {
		refuse(m, s)
		return
	}
	defer socket.Close()
	if err := m.send(message{Type: "opened", Stream: s.id}); err != nil {
		return
	}
	if request.Probe {
		result = "reachable"
		_ = s.Close()
		return
	}
	r.history.attach(event.ID, s)
	if relayTCP(session, socket, s) == nil {
		result = "closed"
	}
}

func (r *runtime) probe(e endpoint, consumer string, check *ProbeCheck) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, openTimeout)
	defer cancel()
	var conn io.ReadWriteCloser
	var err error
	if e.Edge == "" {
		conn, err = r.dialTarget(ctx, e.Address)
	} else {
		conn, err = r.open(ctx, e, consumer, newID(), check == nil) // the edge closes a probe at once: a check still has to talk
	}
	if err != nil {
		return nil, fmt.Errorf("tcp check failed: %w", err)
	}
	defer conn.Close()
	if check == nil {
		return map[string]string{"tcp": "reachable"}, nil
	}
	if err := runProbeCheck(ctx, conn, check); err != nil {
		return nil, err
	}
	return map[string]string{"protocol": "reachable"}, nil
}
