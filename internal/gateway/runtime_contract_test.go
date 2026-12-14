package gateway

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"testing"
	"time"
)

func TestRunRejectsInvalidStartupBeforeListening(t *testing.T) {
	for _, opts := range []Options{
		{Edge: true},
		{Control: "localhost:0"},
		{Directory: t.TempDir(), Control: "127.0.0.1:0", Networks: "{"},
	} {
		if err := Run(context.Background(), opts, nil); err == nil {
			t.Fatalf("Run(%+v) unexpectedly succeeded", opts)
		}
	}
}

func TestPrepareSocketsReusesExistingAndClosesPartialOnFailure(t *testing.T) {
	old, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	oldPort := old.Addr().(*net.TCPAddr).Port
	blockedPort := occupied.Addr().(*net.TCPAddr).Port
	r := &runtime{networks: map[string]network{"loopback": {Bind: netip.MustParseAddr("127.0.0.1")}}, sockets: map[string]net.Listener{old.Addr().String(): old}}
	got, err := r.prepareSockets(configuration{Listeners: map[string]listener{
		"reuse":   {Network: "loopback", Port: oldPort},
		"blocked": {Network: "loopback", Port: blockedPort},
	}})
	if err == nil || got != nil {
		t.Fatalf("prepareSockets = (%v, %v), want failure", got, err)
	}
	if _, err := net.DialTimeout("tcp", old.Addr().String(), 100*time.Millisecond); err != nil {
		t.Fatalf("reused socket closed: %v", err)
	}
}

func TestCommitCancelledAndSuccessfulWithoutRebind(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &runtime{ctx: ctx}
	if err := r.commit(state{}, true); err == nil {
		t.Fatal("cancelled commit succeeded")
	}
	r = &runtime{ctx: context.Background(), path: filepath.Join(t.TempDir(), "state.json")}
	next := state{}.publish(empty())
	if err := r.commit(next, false); err != nil {
		t.Fatal(err)
	}
	if r.state.Current != 1 {
		t.Fatalf("state revision = %d", r.state.Current)
	}
}

func TestInstallSocketsStartsAndStopsListenerWorker(t *testing.T) {
	sock, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{sockets: map[string]net.Listener{}}
	r.mu.Lock()
	r.installSockets(map[string]net.Listener{"listener": sock})
	r.mu.Unlock()
	conn, err := net.Dial("tcp", sock.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	newSock, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.installSockets(map[string]net.Listener{"replacement": newSock})
	r.mu.Unlock()
	if _, err := net.DialTimeout("tcp", sock.Addr().String(), 50*time.Millisecond); err == nil {
		t.Fatal("replaced socket remains open")
	}
	newSock.Close()
	r.workers.Wait()
}
