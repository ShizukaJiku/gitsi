package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
)

type edgeSession struct {
	socket   net.Conn
	requests chan openRequest
	catalog  map[string]offer
}

type pendingOpen struct {
	edge   string
	owner  *edgeSession
	output chan openResult
	done   chan struct{}
}

type openResult struct {
	socket  net.Conn
	failure string
}

func (r *runtime) registerEdge(conn net.Conn, first message) {
	r.mu.Lock()
	valid := identifier.MatchString(first.ID) && equal(r.state.Trusted[first.ID], hash(first.Key))
	peer := &edgeSession{socket: conn, requests: make(chan openRequest, 16)}
	if valid {
		if old := r.edges[first.ID]; old != nil {
			old.socket.Close()
		}
		r.edges[first.ID] = peer
	}
	r.mu.Unlock()
	if !valid {
		_ = write(conn, message{Type: "result", Failure: "gateway edge authentication failed"})
		return
	}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.edges[first.ID] == peer {
			delete(r.edges, first.ID)
		}
	}()
	if err := write(conn, message{Type: "registered"}); err != nil {
		return
	}
	for {
		conn.SetDeadline(time.Now().Add(12 * time.Second))
		poll, err := read(conn)
		if err != nil || poll.Type != "poll" || !validCatalog(poll.Catalog) {
			return
		}
		r.mu.Lock()
		valid := r.edges[first.ID] == peer && equal(r.state.Trusted[first.ID], hash(first.Key))
		peer.catalog = poll.Catalog
		r.mu.Unlock()
		if !valid {
			return
		}
		response := message{Type: "idle"}
		timer := time.NewTimer(pollTimeout)
		select {
		case request := <-peer.requests:
			r.mu.Lock()
			pending := r.pending[request.ID]
			if pending != nil && pending.owner == peer {
				response = message{Type: "open", Open: &request}
			}
			r.mu.Unlock()
		case <-timer.C:
		case <-r.ctx.Done():
			timer.Stop()
			return
		}
		timer.Stop()
		if err := write(conn, response); err != nil {
			return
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

func (r *runtime) ready(dest endpoint, consumer string) bool {
	session := r.edges[dest.Edge]
	if session == nil {
		return false
	}
	item := session.catalog[dest.Target]
	return item.Consumer == consumer && slices.Contains(item.Revisions, dest.Revision)
}

func (r *runtime) open(ctx context.Context, dest endpoint, consumer, id string, probe bool) (net.Conn, error) {
	r.mu.Lock()
	peer := r.edges[dest.Edge]
	if !r.ready(dest, consumer) {
		r.mu.Unlock()
		return nil, errors.New("edge disconnected or target revision unavailable")
	}
	pending := &pendingOpen{dest.Edge, peer, make(chan openResult), make(chan struct{})}
	r.pending[id] = pending
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.pending, id)
		close(pending.done)
	}()
	request := openRequest{id, dest.Target, dest.Revision, consumer, probe}
	select {
	case peer.requests <- request:
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, errors.New("edge open queue is full")
	}
	select {
	case response := <-pending.output:
		if response.failure != "" {
			return nil, errors.New(response.failure)
		}
		return response.socket, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *runtime) attach(conn net.Conn, first message) bool {
	r.mu.Lock()
	p := r.pending[first.ID]
	valid := p != nil && r.edges[p.edge] == p.owner && equal(r.state.Trusted[p.edge], hash(first.Key))
	if valid {
		delete(r.pending, first.ID)
	}
	r.mu.Unlock()
	if !valid {
		_ = write(conn, message{Type: "result", Failure: "unknown or unauthorized gateway stream"})
		return false
	}
	if first.Failure != "" {
		select {
		case p.output <- openResult{failure: "edge rejected the target or could not connect"}:
		case <-p.done:
		case <-r.ctx.Done():
		}
		return false
	}
	if err := write(conn, message{Type: "attached"}); err != nil {
		return false
	}
	conn.SetDeadline(time.Time{})
	select {
	case p.output <- openResult{socket: conn}:
		return true
	case <-p.done:
	case <-r.ctx.Done():
	}
	return false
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
	current := r.state.active().Targets[name]
	item := offer{Consumer: current.Consumer}
	for rev := r.state.Current; rev > 0 && len(item.Revisions) < 1024; rev-- {
		dest := r.state.History[rev].Targets[name]
		if dest.Address == "" || dest.Consumer != current.Consumer {
			break // a deletion or grant change withdraws the earlier versions
		}
		if dest != r.state.History[rev-1].Targets[name] {
			item.Revisions = append(item.Revisions, rev)
		}
	}
	slices.Reverse(item.Revisions)
	return item
}

func (r *runtime) edgeLoop(dial DialHub) {
	for r.ctx.Err() == nil {
		if r.allowed() {
			r.setEdgeStatus(false, "connecting")
			conn, err := dial(r.ctx)
			if err == nil {
				status := r.edgeSession(conn, dial)
				conn.Close()
				r.setEdgeStatus(false, status)
			} else {
				r.setEdgeStatus(false, "ssh connection or negotiation failed")
			}
		} else {
			r.setEdgeStatus(false, "gateway policy is disabled")
		}
		select {
		case <-time.After(2 * time.Second):
		case <-r.ctx.Done():
		}
	}
}

func (r *runtime) allowed() bool { return r.opts.Allowed == nil || r.opts.Allowed() }

func (r *runtime) setEdgeStatus(connected bool, status string) {
	r.mu.Lock()
	r.connected, r.edgeStatus = connected, status
	r.mu.Unlock()
}

func (r *runtime) edgeSession(c *hubclient.Conn, dial DialHub) string {
	if !c.Has(Capability) {
		return "hub does not offer the gateway capability"
	}
	reply, err := exchange(c, message{Type: "register", ID: r.opts.ID, Key: r.opts.Token})
	if err != nil || reply.Type != "registered" {
		return "hub did not accept gateway registration; check trust and startup"
	}
	r.setEdgeStatus(true, "connected")
	for r.ctx.Err() == nil && r.allowed() {
		reply, err := exchange(c, message{Type: "poll", Catalog: r.catalog()})
		if err != nil {
			return "gateway control channel ended"
		}
		if reply.Type == "idle" {
			continue
		}
		if reply.Type != "open" || reply.Open == nil {
			return "invalid gateway control response"
		}
		request := *reply.Open
		select {
		case r.slots <- struct{}{}:
			r.start(func() { defer func() { <-r.slots }(); r.openTarget(request, dial) })
		default:
			// An overloaded edge lets the queued connection hit the hub's open deadline.
		}
	}
	return "gateway polling stopped"
}

func exchange(c *hubclient.Conn, request message) (message, error) {
	timer := time.AfterFunc(10*time.Second, func() { c.Close() })
	defer timer.Stop()
	if err := write(c.RW, request); err != nil {
		return message{}, err
	}
	return read(c.RW)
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

func (r *runtime) replyFailure(request openRequest, dial DialHub) {
	ctx, cancel := context.WithTimeout(r.ctx, openTimeout)
	defer cancel()
	channel, err := dial(ctx)
	if err != nil {
		return
	}
	defer channel.Close()
	_ = write(channel.RW, message{Type: "attach", ID: request.ID, Key: r.opts.Token, Failure: "target unavailable"})
}

func (r *runtime) openTarget(request openRequest, dial DialHub) {
	dest, err := r.resolveTarget(request)
	if err != nil || !r.allowed() {
		r.replyFailure(request, dial)
		return
	}
	event := logEntry{ID: request.ID, Consumer: request.Consumer, Destination: dest.Address, Revision: request.Revision}
	finish := r.track(event)
	result := "failed"
	defer func() { finish(result) }()
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	socket, err := (&net.Dialer{}).DialContext(ctx, "tcp", dest.Address)
	cancel()
	if err != nil {
		r.replyFailure(request, dial)
		return
	}
	defer socket.Close()
	// The SSH stream inherits this context for its entire lifetime, not just setup.
	sessionCtx, stop := context.WithCancel(r.ctx)
	defer stop()
	timeout := time.AfterFunc(openTimeout, stop)
	channel, err := dial(sessionCtx)
	if err != nil {
		timeout.Stop()
		return
	}
	defer channel.Close()
	if write(channel.RW, message{Type: "attach", ID: request.ID, Key: r.opts.Token}) != nil {
		timeout.Stop()
		return
	}
	reply, err := read(channel.RW)
	if !timeout.Stop() || err != nil || reply.Type != "attached" {
		return
	}
	if request.Probe {
		result = "reachable"
		return
	}
	if relayFrames(r.ctx, socket, channel.RW, channel, false) == nil {
		result = "closed"
	}
}

func (r *runtime) probe(e endpoint, consumer string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, openTimeout)
	defer cancel()
	var conn net.Conn
	var err error
	if e.Edge == "" {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", e.Address)
	} else {
		conn, err = r.open(ctx, e, consumer, newID(), true)
	}
	if err != nil {
		return nil, fmt.Errorf("tcp check failed: %w", err)
	}
	conn.Close()
	return map[string]string{"tcp": "reachable"}, nil
}
