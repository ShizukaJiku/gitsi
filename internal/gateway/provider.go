package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// A provider is a destination the edge answers itself. Nothing listens for it: the edge gateway hands the hub's stream to the
// handler in memory, so only the edge's SSH session reaches it, never a web page or another program on this machine. The
// loopback address its target declares only names it.

// providerIdle closes a connection the client left open or dropped: the pipe has no half-close to say so.
const providerIdle = 10 * time.Second

// loopbackName reports whether address is a loopback host and a port, what a provider's target declares.
func loopbackName(address string) bool {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && addressOK(address) && (host == "localhost" || ip != nil && ip.IsLoopback())
}

// dialTarget connects to a destination of this machine: a provider of this session, or else the address itself.
func (r *runtime) dialTarget(ctx context.Context, address string) (net.Conn, error) {
	if h := r.opts.Providers[address]; h != nil {
		return serveInMemory(h), nil
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}

// serveInMemory returns a connection whose other end h serves, as one HTTP connection.
func serveInMemory(h http.Handler) net.Conn {
	client, server := net.Pipe()
	ln := &singleListener{conn: make(chan net.Conn, 1), done: make(chan struct{})}
	ln.conn <- server
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: providerIdle,
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed || s == http.StateHijacked {
				ln.Close()
			}
		}}
	go srv.Serve(ln) // ends when the connection closes: the caller closes its end
	return client
}

// singleListener accepts one connection and then waits until it closes.
type singleListener struct {
	conn chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *singleListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.done:
		return nil, errors.New("the provider connection ended")
	}
}

func (l *singleListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *singleListener) Addr() net.Addr { return &net.TCPAddr{} }
