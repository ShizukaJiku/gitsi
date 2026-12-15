package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEgressHost(t *testing.T) {
	for entry, want := range map[string]string{"API.Example.com": "api.example.com", " *.Example.com ": "*.example.com", "10.0.0.7": "10.0.0.7"} {
		if got, err := EgressHost(entry); err != nil || got != want {
			t.Errorf("%q: %q %v", entry, got, err)
		}
	}
	for _, bad := range []string{"", "*", "*.", "*.com", "*.10.0.0.1", "a.*.com", "*a.com", "https://a.com", "a.com:443", "a.com/x", "a.com.", "a b", "**.a.com"} {
		if got, err := EgressHost(bad); err == nil {
			t.Errorf("%q was accepted as %q", bad, got)
		}
	}
}

func TestEgressListed(t *testing.T) {
	list := []string{"api.example.com", "*.dominio.com"}
	for host, want := range map[string]bool{
		"api.example.com": true, "API.example.com.": true, "a.dominio.com": true, "a.b.dominio.com": true,
		"example.com": false, "x.api.example.com": false, "dominio.com": false, ".dominio.com": false,
		"malodominio.com": false, "dominio.com.malo.com": false, "": false,
	} {
		if got := EgressListed(list, host); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
}

// egressRig is an edge and a hub joined by a pipe. "localhost" is the listed host and 127.0.0.1 the one that is not: both lead to
// the same server, and the hub's dials are counted.
type egressRig struct {
	*Egress
	url      string
	stop     func()
	connects atomic.Int32
	served   atomic.Int32 // streams that reached the hub

	mu     sync.Mutex
	hosts  []string // the hub's live list
	wire   net.Conn
	refuse error
}

func newEgressRig(t *testing.T) *egressRig {
	t.Helper()
	r := &egressRig{hosts: []string{"localhost"}}
	r.Egress = &Egress{
		Allowed: func() error { return nil },
		Connect: func(context.Context) (*Link, []string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.connects.Add(1)
			if r.refuse != nil {
				return nil, nil, r.refuse
			}
			a, b := net.Pipe()
			r.wire = a
			go func() {
				_ = ServeEgress(context.Background(), NewLink(b, nil), func() ([]string, error) {
					r.served.Add(1)
					r.mu.Lock()
					defer r.mu.Unlock()
					return r.hosts, nil
				})
				b.Close()
			}()
			return NewLink(a, func() { a.Close() }), slices.Clone(r.hosts), nil
		},
	}
	address, stop, err := r.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r.url, r.stop = address, sync.OnceFunc(stop)
	t.Cleanup(r.stop)
	return r
}

// client goes out through the proxy, with a new connection per request.
func (r *egressRig) client(t *testing.T) *http.Client {
	t.Helper()
	u, err := url.Parse(r.url)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
}

func get(c *http.Client, address string) (int, string, error) {
	resp, err := c.Get(address)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestEgressSplitsByDestination(t *testing.T) {
	big := strings.Repeat("x", 3*window)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Host+big) })
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	r := newEgressRig(t)
	c := r.client(t)
	tls := secure.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tls.ServerName = "example.com" // what the test certificate covers
	c.Transport.(*http.Transport).TLSClientConfig = tls

	for _, server := range []string{plain.URL, secure.URL} {
		listed := strings.Replace(server, "127.0.0.1", "localhost", 1)
		before := r.served.Load()
		if code, body, err := get(c, server); err != nil || code != 200 || !strings.HasSuffix(body, big) || r.served.Load() != before {
			t.Fatalf("%s must go out from the edge: %d %v, %d through the hub", server, code, err, r.served.Load()-before)
		}
		if code, body, err := get(c, listed); err != nil || code != 200 || !strings.HasSuffix(body, big) || r.served.Load() != before+1 {
			t.Fatalf("%s must go out through the hub: %d %v, %d through the hub", listed, code, err, r.served.Load()-before)
		}
	}
	if direct, hub := r.Failures(); len(direct) != 0 || hub != nil {
		t.Fatalf("%v %v", direct, hub)
	}
}

func TestEgressNeedsItsPassword(t *testing.T) {
	r := newEgressRig(t)
	u, _ := url.Parse(r.url)
	for _, user := range []*url.Userinfo{nil, url.UserPassword("gitsi", "guess")} {
		u.User = user
		c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
		if code, _, err := get(c, "http://localhost:1/"); err != nil || code != http.StatusProxyAuthRequired {
			t.Fatalf("%v: %d %v", user, code, err)
		}
	}
	if r.served.Load() != 0 {
		t.Fatal("it reached the hub")
	}
}

// The hub decides with its own list, also when the edge believes something else.
func TestEgressHubChecksItsListAgain(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	r := newEgressRig(t)
	r.mu.Lock()
	r.hosts = nil // removed after the edge got the list
	r.mu.Unlock()
	if code, _, err := get(r.client(t), strings.Replace(server.URL, "127.0.0.1", "localhost", 1)); err != nil || code != http.StatusBadGateway {
		t.Fatalf("%d %v", code, err)
	}
	if _, hub := r.Failures(); hub == nil || !strings.Contains(hub.Error(), "does not list localhost") {
		t.Fatal(hub)
	}
}

func TestEgressReconnectsWithTheNextConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer server.Close()
	listed := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	r := newEgressRig(t)
	c := r.client(t)
	drop := func(refuse error) {
		r.mu.Lock()
		r.refuse = refuse
		r.wire.Close()
		r.mu.Unlock()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			r.Egress.mu.Lock()
			gone := r.link == nil
			r.Egress.mu.Unlock()
			if gone {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the edge did not notice that the session dropped")
			}
		}
	}
	drop(nil)
	if n := r.connects.Load(); n != 1 {
		t.Fatalf("nobody asked for it yet, and it connected %d times", n)
	}
	if code, body, err := get(c, listed); err != nil || code != 200 || body != "ok" || r.connects.Load() != 2 {
		t.Fatalf("%d %q %v, connected %d times", code, body, err, r.connects.Load())
	}

	drop(errors.New("the hub is off"))
	for range 3 { // the ones that come right after a failure share its answer
		if code, _, err := get(c, listed); err != nil || code != http.StatusBadGateway {
			t.Fatalf("%d %v", code, err)
		}
	}
	if n := r.connects.Load(); n != 3 {
		t.Fatalf("connected %d times", n)
	}
	if code, body, err := get(c, server.URL); err != nil || code != 200 || body != "ok" {
		t.Fatalf("what goes out from the edge does not need the hub: %d %v", code, err)
	}
}

func TestEgressReportsWhatTheEdgeCouldNotReach(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String()
	l.Close()
	r := newEgressRig(t)
	if code, _, err := get(r.client(t), dead); err != nil || code != http.StatusBadGateway {
		t.Fatalf("%d %v", code, err)
	}
	if direct, hub := r.Failures(); !slices.Equal(direct, []string{"127.0.0.1"}) || hub != nil {
		t.Fatalf("%v %v", direct, hub)
	}
}

func TestEgressStopsWhenItIsNotAllowedOrCloses(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	r := newEgressRig(t)
	off := atomic.Bool{}
	r.Allowed = func() error {
		if off.Load() {
			return errors.New("off")
		}
		return nil
	}
	c := r.client(t)
	if code, _, err := get(c, server.URL); err != nil || code != http.StatusNotFound {
		t.Fatalf("%d %v", code, err)
	}
	off.Store(true)
	if code, _, err := get(c, server.URL); err != nil || code != http.StatusBadGateway {
		t.Fatalf("%d %v", code, err)
	}
	r.stop()
	if _, _, err := get(c, server.URL); err == nil {
		t.Fatal("the proxy still answers")
	}
	if _, err := r.session(); err == nil {
		t.Fatal("a closed one connected again")
	}
}

func TestEgressStartFailsWithoutTheHub(t *testing.T) {
	want := errors.New("no hub")
	e := &Egress{Allowed: func() error { return nil }, Connect: func(context.Context) (*Link, []string, error) { return nil, nil, want }}
	if _, _, err := e.Start(context.Background()); !errors.Is(err, want) {
		t.Fatal(err)
	}
}
