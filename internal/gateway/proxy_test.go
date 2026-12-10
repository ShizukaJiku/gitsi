package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// The offered host is reached through the edge and the other one from the hub, over plain HTTP and CONNECT; the proxy needs its
// password, and a withdrawn target or the end of the session cuts it.
func TestBuildProxyRoutesOfferedHostsThroughTheEdge(t *testing.T) {
	answer := func(text string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Proxy-Authorization") != "" {
				text = "leaked the proxy password"
			}
			io.WriteString(w, text)
		})
	}
	offered, direct := httptest.NewTLSServer(answer("offered")), httptest.NewServer(answer("direct"))
	defer offered.Close()
	defer direct.Close()
	host := offered.Listener.Addr().String()

	edgeDir, hubDir := t.TempDir(), t.TempDir()
	s := state{History: map[uint64]configuration{}, Trusted: map[string]string{}}.publish(configuration{Targets: map[string]target{
		"repo": {Address: host, Consumer: buildConsumer}, "other": {Address: "db.test:5432", Consumer: "app"},
	}})
	if err := s.save(filepath.Join(edgeDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	hosts, err := BuildHosts(edgeDir)
	if err != nil || len(hosts) != 1 || hosts[0] != host {
		t.Fatalf("only build targets are offered: %v %v", hosts, err)
	}

	edge, hubSide := net.Pipe()
	served := make(chan error, 1)
	go func() {
		first, err := proto.ReadFrame(hubSide)
		if err == nil && !IsProxyRequest(first) {
			t.Error("not recognised as a proxy request")
		}
		served <- ServeBuildProxy(context.Background(), first, hubSide, hubSide, hubDir)
	}()
	address, stop, err := OfferBuildHosts(context.Background(), edge, func() { edge.Close(); hubSide.Close() }, edgeDir, "me@pc", hosts, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := url.Parse(address)
	if err != nil || proxy.Hostname() != "127.0.0.1" {
		t.Fatalf("%q %v", address, err)
	}
	get := func(proxy *url.URL, target string) (string, error) {
		transport := offered.Client().Transport.(*http.Transport).Clone()
		transport.Proxy, transport.DisableKeepAlives = http.ProxyURL(proxy), true
		res, err := (&http.Client{Transport: transport}).Get(target)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res.Status + " " + string(body), err
	}
	for target, want := range map[string]string{offered.URL: "200 OK offered", direct.URL: "200 OK direct"} {
		if got, err := get(proxy, target); err != nil || got != want {
			t.Fatalf("%s: %q %v", target, got, err)
		}
	}
	live, err := ListProxies(hubDir)
	if err != nil || len(live) != 1 || live[0].Edge != "me@pc" || live[0].URL != address {
		t.Fatalf("the session should be registered: %v %v", live, err)
	}
	if got, err := ResolveProxy(hubDir, ""); err != nil || got != address {
		t.Fatalf("the only live proxy is the default: %q %v", got, err)
	}
	if _, err := ResolveProxy(hubDir, "other@pc"); err == nil || !strings.Contains(err.Error(), "other@pc") {
		t.Fatalf("--via an edge without a proxy must fail: %v", err)
	}
	anonymous := *proxy
	anonymous.User = url.UserPassword("gitsi", "guess")
	if got, err := get(&anonymous, direct.URL); err != nil || !strings.HasPrefix(got, "407 ") {
		t.Fatalf("a wrong password must be refused: %q %v", got, err)
	}

	// withdrawn while running: the edge refuses it even though the hub still routes it there
	if err := s.publish(configuration{}).save(filepath.Join(edgeDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := get(proxy, offered.URL); err == nil {
		t.Fatalf("a withdrawn target must not be reachable: %q", got)
	}

	stop()
	<-served
	if got, err := get(proxy, direct.URL); err == nil {
		t.Fatalf("the proxy must end with the session: %q", got)
	}
	if live, _ := ListProxies(hubDir); len(live) != 0 {
		t.Fatalf("the registry must be emptied when the session closes: %v", live)
	}
	for dir, want := range map[string]string{edgeDir: `"destination":"` + host, hubDir: `"profile":"edge"`} {
		raw, err := os.ReadFile(filepath.Join(dir, "connections.log"))
		if err != nil || !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in the log: %s %v", want, raw, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(edgeDir, "connections.log")); strings.Contains(string(raw), direct.Listener.Addr().String()) {
		t.Fatalf("the edge dialled a host it does not offer: %s", raw)
	}
}
