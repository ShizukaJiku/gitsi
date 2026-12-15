package gateway

// The way out of an agent that runs on the edge (docs/AGENT.md): an HTTP proxy on the edge's loopback that sends the hosts the hub
// lists through the session with the hub, which dials them, and dials every other one itself.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// EgressCapability identifies this feature in the SSH handshake.
const EgressCapability = "agent-egress-v1"

// EgressHost normalizes an entry of the hub's list: a host, or *.domain for every host under domain (not domain itself).
func EgressHost(entry string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(entry))
	name, wildcard := strings.CutPrefix(host, "*.")
	if !addressOK(net.JoinHostPort(name, "443")) || strings.HasSuffix(name, ".") || wildcard && (!strings.Contains(name, ".") || net.ParseIP(name) != nil) {
		return "", fmt.Errorf("invalid host %q: use a name such as api.example.com, or *.example.com for everything under it", entry)
	}
	return host, nil
}

// EgressListed tells whether the hub's list includes host.
func EgressListed(list []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return slices.ContainsFunc(list, func(entry string) bool {
		if domain, wildcard := strings.CutPrefix(entry, "*"); wildcard {
			return len(host) > len(domain) && strings.HasSuffix(host, domain)
		}
		return host == entry
	})
}

// ServeEgress is the hub's side: it dials the connections the edge asks for. It checks its own list each time, whatever the edge
// believes, so that removing a host takes effect at once.
func ServeEgress(ctx context.Context, link *Link, hosts func() ([]string, error)) error {
	return link.Serve(ctx, func(ctx context.Context, target string, accept func() (io.ReadWriteCloser, error)) error {
		host, _, err := net.SplitHostPort(target)
		if err != nil || !addressOK(target) {
			return errors.New("invalid destination")
		}
		list, err := hosts()
		if err != nil {
			return errors.New("the hub cannot read its list of hosts")
		}
		if !EgressListed(list, host) {
			return errors.New("the hub does not list " + host)
		}
		dialing, cancel := context.WithTimeout(ctx, 10*time.Second)
		socket, err := (&net.Dialer{}).DialContext(dialing, "tcp", target)
		cancel()
		if err != nil {
			return errors.New("the hub cannot reach " + host)
		}
		defer socket.Close()
		stream, err := accept()
		if err != nil {
			return err
		}
		return relayTCP(ctx, socket, stream)
	})
}

// egressRetry is how long a failed attempt to reach the hub answers for the connections that come right after it.
const egressRetry = 5 * time.Second

// Egress is the edge's side.
type Egress struct {
	// Connect opens a session with the hub and returns it with the hub's list.
	Connect func(context.Context) (*Link, []string, error)
	// Allowed reports why the feature may no longer be used.
	Allowed func() error

	ctx     context.Context
	workers sync.WaitGroup

	mu     sync.Mutex // held while connecting: the connections that come meanwhile wait for the same session
	link   *Link      // nil when the session dropped
	failed error
	tried  time.Time

	state  sync.Mutex
	hosts  []string
	direct map[string]bool // hosts this machine could not reach
	hub    error           // the last failure through the hub
}

// Start connects with the hub and opens the proxy. It returns its URL, password included, and what closes everything.
func (e *Egress) Start(ctx context.Context) (string, func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	e.ctx, e.direct = ctx, map[string]bool{}
	stop := func() {
		cancel()
		e.mu.Lock() // waits for whoever was connecting; after it nobody starts again
		e.link = nil
		e.mu.Unlock()
		e.workers.Wait()
	}
	if _, err := e.session(); err != nil {
		stop()
		return "", nil, err
	}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		stop()
		return "", nil, err
	}
	proxy, address := newConnectProxy(ctx, socket.Addr().String(), e.dial)
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second}
	go server.Serve(socket)
	return address, func() { server.Close(); stop() }, nil
}

// Hosts is the hub's list, as of the last time it connected.
func (e *Egress) Hosts() []string {
	e.state.Lock()
	defer e.state.Unlock()
	return e.hosts
}

// Failures returns the hosts outside the list that this machine could not reach, and the last failure through the hub.
func (e *Egress) Failures() ([]string, error) {
	e.state.Lock()
	defer e.state.Unlock()
	return slices.Sorted(maps.Keys(e.direct)), e.hub
}

// session returns the session with the hub. When it dropped, the next connection that needs it opens another one.
func (e *Egress) session() (*Link, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ctx.Err(); err != nil {
		return nil, err
	}
	if e.link != nil {
		return e.link, nil
	}
	if e.failed != nil && time.Since(e.tried) < egressRetry {
		return nil, e.failed
	}
	link, hosts, err := e.Connect(e.ctx)
	if e.failed, e.tried = err, time.Now(); err != nil {
		return nil, err
	}
	e.link = link
	e.state.Lock()
	e.hosts = hosts
	e.state.Unlock()
	e.workers.Go(func() {
		_ = link.Serve(e.ctx, nil)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.link = nil
	})
	return link, nil
}

func (e *Egress) dial(ctx context.Context, address string) (io.ReadWriteCloser, func(string), error) {
	address = strings.ToLower(address)
	host, _, err := net.SplitHostPort(address)
	if err != nil || !addressOK(address) {
		return nil, nil, errors.New("invalid destination")
	}
	if err := e.Allowed(); err != nil {
		return nil, nil, err
	}
	done := func(string) {}
	if EgressListed(e.Hosts(), host) {
		conn, err := e.throughHub(ctx, address)
		if err != nil {
			if ctx.Err() == nil {
				e.state.Lock()
				e.hub = fmt.Errorf("%s: %w", host, err)
				e.state.Unlock()
			}
			return nil, nil, err
		}
		return conn, done, nil
	}
	dialing, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialing, "tcp", address)
	if err != nil {
		if ctx.Err() == nil { // the agent did not give up before
			e.state.Lock()
			e.direct[host] = true
			e.state.Unlock()
		}
		return nil, nil, err
	}
	return conn, done, nil
}

func (e *Egress) throughHub(ctx context.Context, address string) (io.ReadWriteCloser, error) {
	link, err := e.session()
	if err != nil {
		return nil, err
	}
	return link.Open(ctx, address)
}
