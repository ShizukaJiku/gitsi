package gateway

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func proxyListener(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(aProxy)
	t.Cleanup(srv.Close)
	return "http://gitsi:AAAA@" + srv.Listener.Addr().String()
}

// aProxy asks for the password as the build proxy does.
var aProxy = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Proxy-Authenticate", proxyRealm)
	w.WriteHeader(http.StatusProxyAuthRequired)
})

func TestResolveProxyCases(t *testing.T) {
	dir := t.TempDir()
	if got, err := ResolveProxy(dir, ""); err != nil || got != "" {
		t.Fatalf("no proxy is not an error: %q %v", got, err)
	}
	a, b := proxyListener(t), proxyListener(t)
	now := time.Now()
	for edge, u := range map[string]string{"u@a": a, "u@b": b} {
		withdraw, err := registerProxy(dir, ProxyInfo{Edge: edge, URL: u, Since: now})
		if err != nil {
			t.Fatal(err)
		}
		defer withdraw()
	}
	if _, err := ResolveProxy(dir, ""); err == nil || !strings.Contains(err.Error(), "u@a") || !strings.Contains(err.Error(), "--via") {
		t.Fatalf("several proxies without --via must list them: %v", err)
	}
	if got, err := ResolveProxy(dir, "u@b"); err != nil || got != b {
		t.Fatalf("--via picks one: %q %v", got, err)
	}
}

func TestStaleProxyRecordIsRemoved(t *testing.T) {
	dir := t.TempDir()
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := closed.Addr().String()
	closed.Close()
	if _, err := registerProxy(dir, ProxyInfo{Edge: "u@gone", URL: "http://gitsi:AAAA@" + addr}); err != nil {
		t.Fatal(err)
	}
	if live, err := ListProxies(dir); err != nil || len(live) != 0 {
		t.Fatalf("stale record listed: %v %v", live, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "proxy", "u@gone.json")); !os.IsNotExist(err) {
		t.Fatalf("stale record not deleted: %v", err)
	}
}

func TestWithdrawKeepsANewerSession(t *testing.T) {
	dir := t.TempDir()
	u := proxyListener(t)
	old, _ := registerProxy(dir, ProxyInfo{Edge: "u@a", URL: u, Since: time.Now()})
	newer, _ := registerProxy(dir, ProxyInfo{Edge: "u@a", URL: u, Since: time.Now().Add(time.Second)})
	defer newer()
	old()
	if live, _ := ListProxies(dir); len(live) != 1 {
		t.Fatalf("the older session removed the newer record: %v", live)
	}
}

// A record that cannot be read may be the one a newer session is writing: it stays, and nobody is told the proxy was lost.
func TestWithdrawKeepsARecordItCannotRead(t *testing.T) {
	dir := t.TempDir()
	withdraw, err := registerProxy(dir, ProxyInfo{Edge: "u@a", URL: "http://gitsi:AAAA@127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	path := proxyFile(dir, "u@a")
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil { // a folder: reading it fails
		t.Fatal(err)
	}
	if withdraw() {
		t.Error("the edge is told that its proxy was lost")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the record was removed: %v", err)
	}
}
