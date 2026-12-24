package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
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
	}}, false)
	if err == nil || got != nil {
		t.Fatalf("prepareSockets = (%v, %v), want failure", got, err)
	}
	if _, err := net.DialTimeout("tcp", old.Addr().String(), 100*time.Millisecond); err != nil {
		t.Fatalf("reused socket closed: %v", err)
	}
}

// A port that another program took does not keep the rest of the gateway from starting, nor from changing afterwards.
func TestATakenPortStopsOnlyItsListener(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := occupied.Addr().(*net.TCPAddr).Port
	r := &runtime{opts: Options{Directory: t.TempDir()}, networks: map[string]network{"loopback": {Bind: netip.MustParseAddr("127.0.0.1")}}}
	cfg := configuration{Listeners: map[string]listener{"blocked": {Network: "loopback", Port: port}}}
	for _, starting := range []bool{true, false} {
		if got, err := r.prepareSockets(cfg, starting); err != nil || len(got) != 0 || r.unbound[occupied.Addr().String()] == "" {
			t.Fatal(starting, got, err, r.unbound)
		}
	}
	r.ctx = t.Context()
	r.state = state{Current: 1, History: map[uint64]configuration{1: cfg}}
	const name = "ds-0123456789abcdef"
	cfg.Listeners[name] = listener{Network: "loopback", Port: port, Remote: endpoint{Edge: "edge", Target: name, Revision: 1}}
	delete(cfg.Listeners, "blocked")
	if _, err := r.devstackProbe(Command{Name: name, Edge: "edge", Revision: 1}); err == nil || !strings.Contains(err.Error(), "another program has port") {
		t.Fatal(err)
	}
	occupied.Close()
	got, err := r.prepareSockets(cfg, false)
	if err != nil || len(got) != 1 || len(r.unbound) != 0 {
		t.Fatal(got, err, r.unbound)
	}
	r.closeNew(got)
}

func TestMatchPrefixReadsOnlyWhatItNeeds(t *testing.T) {
	for _, c := range []struct {
		answer string
		expect []string
		want   bool
	}{{"OK", []string{"OK ready", "OK"}, true}, {"ABEF", []string{"ABCDE", "ABEF"}, true}, {"OK rea", []string{"OK ready"}, false}, {"NO", []string{"OK"}, false}} {
		near, far := net.Pipe() // it stays open after the answer, as a server that waits
		go func() { _, _ = far.Write([]byte(c.answer)); time.Sleep(50 * time.Millisecond); far.Close() }()
		if got := MatchPrefix(near, c.expect); got != c.want {
			t.Errorf("%q in %q: %v", c.answer, c.expect, got)
		}
		near.Close()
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

// The key is the only credential of the control port, which may be open beyond this machine.
func TestControlRefusesAnAdminWithoutTheKey(t *testing.T) {
	stopped := false
	r := &runtime{ctx: t.Context(), stop: func() { stopped = true }, key: "the-right-key", state: state{}.publish(empty())}
	ask := func(key, verb string) message {
		t.Helper()
		near, far := net.Pipe()
		defer near.Close()
		done := make(chan struct{})
		go func() { defer close(done); r.acceptControl(far) }()
		near.SetDeadline(time.Now().Add(5 * time.Second))
		if err := write(near, message{Type: "admin", Key: key, Command: &Command{Verb: verb}}); err != nil {
			t.Fatal(err)
		}
		answer, err := read(near)
		if err != nil {
			t.Fatal(err)
		}
		<-done
		return answer
	}
	for _, key := range []string{"wrong", ""} {
		for _, verb := range []string{"status", "down"} {
			if got := ask(key, verb); got.Failure != "gateway control authentication failed" || got.Data != nil || stopped {
				t.Errorf("key %q, %s: %+v, stopped: %v", key, verb, got, stopped)
			}
		}
	}
	if got := ask("the-right-key", "down"); got.Failure != "" || !stopped {
		t.Fatalf("the right key must work: %+v", got)
	}
	r.key = "" // a runtime without a key must not match an empty one
	if got := ask("", "status"); got.Failure == "" {
		t.Error("an empty key was accepted")
	}
}

// The source subnet ties a connection to its consumer: a client from elsewhere never reaches the target.
func TestListenerServesOnlyItsNetworksClients(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "reached")
			conn.Close()
		}
	}()
	for source, want := range map[string]string{"192.0.2.0/24": "", "127.0.0.0/8": "reached"} {
		socket, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := socket.Addr().String()
		cfg := empty()
		cfg.Listeners["db"] = listener{Port: socket.Addr().(*net.TCPAddr).Port, Network: "shared", Consumer: "web", Active: "local",
			Local: endpoint{Address: target.Addr().String()}}
		r := &runtime{ctx: t.Context(), state: state{}.publish(cfg), history: newHistory(t.TempDir()), slots: make(chan struct{}, 1),
			networks: map[string]network{"shared": {Bind: netip.MustParseAddr("127.0.0.1"), Source: netip.MustParsePrefix(source)}},
			sockets:  map[string]net.Listener{address: socket}}
		r.start(func() { r.serveListener(address, socket) })
		client, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		client.SetDeadline(time.Now().Add(5 * time.Second))
		got, err := io.ReadAll(client)
		var timeout net.Error
		if string(got) != want || errors.As(err, &timeout) && timeout.Timeout() {
			t.Errorf("source %s: read %q, %v, want %q", source, got, err, want)
		}
		client.Close()
		socket.Close()
		r.workers.Wait()
	}
}

// Without a control key nobody here knows who has the port: it is asked who it is, and told nothing else.
func TestACommandIsNotSentToWhoeverHasThePort(t *testing.T) {
	stranger, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	seen := make(chan string, 1)
	go func() {
		conn, err := stranger.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		b := make([]byte, 4096)
		n, _ := conn.Read(b)
		seen <- string(b[:n])
	}()
	_, err = Call(t.Context(), Options{Directory: t.TempDir(), Control: stranger.Addr().String()}, Command{Verb: "edge", Token: "the-edge-secret"})
	if !Absent(err) {
		t.Error(err)
	}
	if got := <-seen; strings.Contains(got, "the-edge-secret") || !strings.Contains(got, "status") {
		t.Error(got)
	}
}
