package gateway

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A gateway that cannot take its control port says who has it, and leaves it in the log that gateway logs reads.
func TestStartSaysWhoHasTheControlPort(t *testing.T) {
	start := func(t *testing.T, dir, control string) (stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, Options{Directory: dir, Control: control}, nil) }()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, err := Call(ctx, Options{Directory: dir, Control: control}, Command{Verb: "status"}); err == nil {
				return func() { cancel(); <-done }
			} else if time.Now().After(deadline) {
				t.Fatal(err)
			}
		}
	}
	listen := func(t *testing.T) net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	refused := func(t *testing.T, dir, control string, want ...string) {
		t.Helper()
		err := Run(t.Context(), Options{Directory: dir, Control: control}, nil)
		for _, w := range want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Fatalf("%v, want %q", err, w)
			}
		}
		log := readHistory(dir, "")
		if last := log[len(log)-1]; last.Event != "start-failed" || last.Result != err.Error() {
			t.Fatalf("log: %+v", last)
		}
	}
	free := listen(t)
	control := free.Addr().String()
	free.Close()
	dir := t.TempDir()
	stop := start(t, dir, control)
	refused(t, dir, control, "already runs on this machine")
	refused(t, t.TempDir(), control, "another gateway of gitsi", "GITSI_GATEWAY_CONTROL=127.0.0.1:")
	stop()

	other := listen(t)
	defer other.Close()
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	refused(t, t.TempDir(), other.Addr().String(), "is in use by", "GITSI_GATEWAY_CONTROL=127.0.0.1:")
}

// Trust is a file: it can be given before the gateway starts, which then uses it. Nothing else can.
func TestTrustWithoutARunningGateway(t *testing.T) {
	o := Options{Directory: filepath.Join(t.TempDir(), "gateway")}
	if _, err := Offline(o, Command{Verb: "edge", Action: "trust", Name: "laptop", Token: strings.Repeat("t", 32)}); err != nil {
		t.Fatal(err)
	}
	s, err := loadState(filepath.Join(o.Directory, "state.json"))
	if err != nil || s.Trusted["laptop"] != hash(strings.Repeat("t", 32)) {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := Offline(o, Command{Verb: "edge", Action: "trust", Name: "bad id"}); err == nil {
		t.Fatal("an invalid id was accepted")
	}
	if _, err := Offline(o, Command{Verb: "listener", Action: "list"}); err != ErrNotRunning {
		t.Fatal(err)
	}
}

func TestARefusedEdgeIsToldHowToBeTrusted(t *testing.T) {
	o := Options{ID: "laptop", IdentityFile: "C:/keys/gitsi"}
	got := refusal(o, "the hub does not trust edge laptop")
	if !strings.Contains(got, "Get-Content 'C:/keys/gitsi.pub' | gitsi run 'gitsi gateway edge trust laptop -public-key-file -'") {
		t.Fatal(got)
	}
	if got := refusal(o, "the gateway is not running on the hub"); strings.Contains(got, "Get-Content") || !strings.Contains(got, "not running") {
		t.Fatal(got)
	}
}
