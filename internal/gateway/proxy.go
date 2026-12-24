package gateway

// The build proxy: while the edge keeps one SSH session open, the hub offers an HTTP proxy on its loopback. Connections to the
// destinations the edge offers travel over that session and the edge dials them; every other one the hub dials itself.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// proxyRealm is how the build proxy asks for its password.
const proxyRealm = `Basic realm="gitsi"`

const (
	// ProxyCapability identifies the build proxy in the SSH handshake.
	ProxyCapability = "build-proxy-v1"
	// buildConsumer is the consumer a target needs for builds to reach it.
	buildConsumer = "build"
)

type duplex struct {
	io.Reader
	io.Writer
}

// BuildHosts lists the host:port destinations the edge's applied configuration offers to builds.
func BuildHosts(directory string) ([]string, error) {
	s, err := loadState(filepath.Join(directory, "state.json"))
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, entry := range s.active().Targets {
		if entry.Consumer == buildConsumer && addressOK(entry.Address) {
			hosts = append(hosts, strings.ToLower(entry.Address))
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), nil
}

// IsProxyRequest tells a build proxy session apart from a gateway registration.
func IsProxyRequest(frame proto.Frame) bool {
	var first message
	return frame.Kind == proto.KindGateway && json.Unmarshal(frame.Payload, &first) == nil && first.Type == "proxy"
}

// OfferBuildHosts asks the hub for a proxy over this session and dials, from this machine, the connections it sends for the
// offered hosts. It returns the proxy URL, valid on the hub until stop is called or the policy is disabled.
func OfferBuildHosts(ctx context.Context, wire io.ReadWriter, closeWire func(), directory, edge string, hosts []string, allowed func() bool) (string, func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	closed := context.AfterFunc(ctx, closeWire)
	stop := func() {
		cancel()
		if closed() {
			closeWire()
		}
		workers.Wait()
	}
	greeting := time.AfterFunc(openTimeout, closeWire)
	err := write(wire, message{Type: "proxy", Hosts: hosts, Edge: edge})
	var reply message
	if err == nil {
		reply, err = read(wire)
	}
	if !greeting.Stop() || err == nil && (reply.Type != "ready" || reply.ID == "") {
		err = errors.Join(err, errors.New("the hub did not open the build proxy"))
	}
	if err != nil {
		stop()
		return "", nil, err
	}
	m := newMux(wire)
	slots := make(chan struct{}, maxStreams)
	workers.Go(func() {
		every(ctx, allowed)
		cancel()
	})
	workers.Go(func() {
		defer cancel()
		_ = m.run(func() {}, func(msg message) error {
			if msg.Type != "open" || msg.Open == nil {
				return errors.New("invalid build proxy message")
			}
			s, request := m.add(msg.Stream), *msg.Open
			select {
			case slots <- struct{}{}:
				workers.Go(func() {
					defer func() { <-slots }()
					dialBuildHost(ctx, m, s, request, directory, allowed)
				})
			default:
				workers.Go(func() { refuse(m, s) })
			}
			return nil
		})
	})
	return reply.ID, stop, nil
}

func dialBuildHost(ctx context.Context, m *mux, s *stream, request openRequest, directory string, allowed func() bool) {
	// read again each time: a target withdrawn while the build runs stops being reachable
	hosts, err := BuildHosts(directory)
	if err != nil || !allowed() || !slices.Contains(hosts, request.Target) {
		refuse(m, s)
		return
	}
	finish := logConnection(directory, logEntry{ID: request.ID, Consumer: buildConsumer, Destination: request.Target})
	result := "failed"
	defer func() { finish(result) }()
	dialing, cancel := context.WithTimeout(ctx, 10*time.Second)
	socket, err := (&net.Dialer{}).DialContext(dialing, "tcp", request.Target)
	cancel()
	if err != nil {
		refuse(m, s)
		return
	}
	defer socket.Close()
	if m.send(message{Type: "opened", Stream: s.id}) == nil && relayTCP(ctx, socket, s) == nil {
		result = "closed"
	}
}

type buildProxy struct {
	mux       *mux
	hosts     []string
	directory string
	ready     chan struct{} // closed once the edge knows
}

// connectProxy is the HTTP proxy itself: it needs a password of its own and dial decides where each connection goes out. dial also
// returns what to call, with the result, when the connection ends.
type connectProxy struct {
	ctx  context.Context
	auth string
	dial func(ctx context.Context, address string) (io.ReadWriteCloser, func(string), error)
}

// newConnectProxy returns a proxy for the listener at address and its URL, password included.
func newConnectProxy(ctx context.Context, address string, dial func(context.Context, string) (io.ReadWriteCloser, func(string), error)) (*connectProxy, string) {
	password := rand.Text()
	return &connectProxy{ctx: ctx, dial: dial, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte("gitsi:"+password))},
		"http://gitsi:" + password + "@" + address
}

// ServeBuildProxy is the hub's side: the proxy listens on loopback, needs a password of its own and lasts as long as the
// edge's session. lost, when not nil, is told the edge that is left without a proxy when the session ends.
func ServeBuildProxy(ctx context.Context, first proto.Frame, in io.Reader, out io.Writer, directory string, lost func(edge string)) error {
	var request message
	if err := json.Unmarshal(first.Payload, &request); err != nil || len(request.Hosts) > maxEntries ||
		slices.ContainsFunc(request.Hosts, func(host string) bool { return !addressOK(host) }) {
		return errors.New("invalid build proxy request")
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p := &buildProxy{mux: newMux(duplex{in, out}), hosts: request.Hosts, directory: directory, ready: make(chan struct{})}
	proxy, address := newConnectProxy(ctx, socket.Addr().String(), p.dial)
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second}
	defer server.Close()
	go server.Serve(socket)
	if ident.Named(request.Edge) {
		withdraw, err := registerProxy(directory, ProxyInfo{Edge: request.Edge, URL: address, Since: time.Now(), Hosts: request.Hosts})
		if err != nil { // no build would find it
			return fmt.Errorf("record the build proxy on the hub: %w", err)
		}
		defer func() {
			if withdraw() && lost != nil {
				lost(request.Edge)
			}
		}()
	}
	if err := p.mux.send(message{Type: "ready", ID: address}); err != nil {
		return err
	}
	close(p.ready)
	err = p.mux.run(func() {}, func(msg message) error {
		if !p.mux.answered(msg) {
			return errors.New("invalid build proxy message from the edge")
		}
		return nil
	})
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// opened waits until the edge has been told that the proxy is ready, which is the first message it expects: a build may find it before.
func (p *buildProxy) opened(ctx context.Context) error {
	select {
	case <-p.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dial connects to address through the edge when it offered it, from the hub otherwise, and records the connection.
func (p *buildProxy) dial(ctx context.Context, address string) (io.ReadWriteCloser, func(string), error) {
	address = strings.ToLower(address)
	if !addressOK(address) {
		return nil, nil, errors.New("invalid destination")
	}
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	event := logEntry{ID: newID(), Consumer: buildConsumer, Destination: address, Profile: "local"}
	if slices.Contains(p.hosts, address) {
		event.Profile = "edge"
	}
	finish := logConnection(p.directory, event)
	var conn io.ReadWriteCloser
	var err error
	if event.Profile == "local" {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	} else if err = p.opened(ctx); err == nil {
		conn, err = p.mux.dial(ctx, openRequest{ID: event.ID, Target: address, Consumer: buildConsumer})
	}
	if err != nil {
		finish("failed")
		return nil, nil, err
	}
	return conn, finish, nil
}

func (p *connectProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !equal(p.auth, r.Header.Get("Proxy-Authorization")) {
		w.Header().Set("Proxy-Authenticate", proxyRealm)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "this is a proxy", http.StatusBadRequest)
		return
	}
	// one connection per request, so that each one is recorded
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
		upstream, finish, err := p.dial(ctx, address)
		if err != nil {
			return nil, err
		}
		near, far := net.Pipe()
		go func() {
			if relayTCP(p.ctx, pipeEnd{far}, upstream) == nil {
				finish("closed")
			} else {
				finish("failed")
			}
			far.Close()
		}()
		return near, nil
	}}
	(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.RawQuery = pr.In.URL.RawQuery // as it came: ReverseProxy drops what it cannot parse
	}, Transport: transport}).ServeHTTP(w, r)
}

// pipeEnd is the relay's side of the pipe of one plain HTTP request. A net.Pipe has no half-close, and an answer without a length
// ends when the server closes: that end closes the whole pipe, which carries nothing after the answer.
type pipeEnd struct{ net.Conn }

func (c pipeEnd) CloseWrite() error { return c.Close() }

func (c pipeEnd) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.ErrClosedPipe) { // closed by CloseWrite: the request is over, it did not fail
		err = io.EOF
	}
	return n, err
}

// tunnel serves CONNECT: bytes pass as they are, so TLS stays between the build tool and the destination.
func (p *connectProxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, finish, err := p.dial(r.Context(), r.Host)
	if err != nil {
		http.Error(w, "cannot reach the destination", http.StatusBadGateway)
		return
	}
	result := "failed"
	defer func() { finish(result) }()
	defer upstream.Close()
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if relayTCP(p.ctx, hijacked{conn, buffered.Reader}, upstream) == nil {
		result = "closed"
	}
}

// hijacked reads what the server had already buffered before the rest of the connection.
type hijacked struct {
	conn net.Conn
	read io.Reader
}

func (h hijacked) Read(p []byte) (int, error)  { return h.read.Read(p) }
func (h hijacked) Write(p []byte) (int, error) { return h.conn.Write(p) }
func (h hijacked) Close() error                { return h.conn.Close() }
func (h hijacked) CloseWrite() error           { closeWrite(h.conn); return nil }
