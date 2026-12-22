package gateway

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestBuildProxyRejectsInvalidRequestsAndSetupFailures(t *testing.T) {
	for name, payload := range map[string][]byte{
		"malformed": []byte("{"),
		"bad host":  mustJSON(t, message{Type: "proxy", Hosts: []string{"not a host"}}),
	} {
		t.Run(name, func(t *testing.T) {
			err := ServeBuildProxy(context.Background(), proto.Frame{Kind: proto.KindGateway, Payload: payload}, nil, nil, t.TempDir(), nil)
			if err == nil {
				t.Fatal("invalid request was accepted")
			}
		})
	}

	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	payload := mustJSON(t, message{Type: "proxy"})
	if err := ServeBuildProxy(context.Background(), proto.Frame{Kind: proto.KindGateway, Payload: payload}, nil, nil, filepath.Join(file, "child"), nil); err == nil {
		t.Fatal("setup failure was ignored")
	}
}

func TestOfferBuildHostsRejectsHubGreeting(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	go func() {
		defer peer.Close()
		var request message
		_ = readFrameMessage(peer, &request)
		_ = write(peer, message{Type: "unexpected"})
	}()
	if _, _, err := OfferBuildHosts(context.Background(), client, func() { client.Close() }, t.TempDir(), "", nil, func() bool { return true }); err == nil {
		t.Fatal("unexpected hub greeting was accepted")
	}
}

func TestBuildProxyDialAndTunnelReportUnreachableTargets(t *testing.T) {
	p := &buildProxy{directory: t.TempDir()}
	if _, _, err := p.dial(context.Background(), "invalid"); err == nil {
		t.Fatal("invalid target was accepted")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	response := httptest.NewRecorder()
	request := httptest.NewRequest("CONNECT", "http://"+address, nil)
	proxy, _ := newConnectProxy(context.Background(), address, p.dial)
	proxy.tunnel(response, request)
	if response.Code != 502 {
		t.Fatalf("unreachable target status = %d, want 502", response.Code)
	}

}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func readFrameMessage(r io.Reader, target *message) error {
	frame, err := proto.ReadFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(frame.Payload, target)
}

// The edge's name comes from the network and names a file with the proxy's password: a hostile one writes nothing.
func TestBuildProxyRegistersOnlyUnderAValidEdgeName(t *testing.T) {
	for edge, want := range map[string][]string{"../../escape": nil, "user@my-laptop": {"hub/gateway/proxy/user@my-laptop.json"}} {
		root := t.TempDir()
		near, far := net.Pipe()
		near.SetDeadline(time.Now().Add(5 * time.Second))
		ended := make(chan error, 1)
		payload := mustJSON(t, message{Type: "proxy", Edge: edge})
		go func() {
			ended <- ServeBuildProxy(t.Context(), proto.Frame{Kind: proto.KindGateway, Payload: payload}, far, far, filepath.Join(root, "hub", "gateway"), nil)
		}()
		if ready, err := read(near); err != nil || ready.Type != "ready" {
			t.Fatalf("%+v %v", ready, err)
		}
		// the session reads this once the proxy is registered, and ignores it
		if err := write(near, message{Type: "window"}); err != nil {
			t.Fatal(err)
		}
		var files []string
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(root, p)
				files = append(files, filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil || !slices.Equal(files, want) {
			t.Errorf("edge %q left %q, want %q (%v)", edge, files, want, err)
		}
		near.Close()
		if err := within(t, "proxy session", ended); err != nil {
			t.Error(err)
		}
	}
}

// After a cut the edge opens a new proxy before the hub sees the old session end: only the last one leaves it without a proxy.
func TestOnlyTheLastProxySessionOfAnEdgeIsReportedLost(t *testing.T) {
	directory := t.TempDir()
	lost := make(chan string, 2)
	open := func() (end func()) {
		near, far := net.Pipe()
		near.SetDeadline(time.Now().Add(5 * time.Second))
		ended := make(chan error, 1)
		payload := mustJSON(t, message{Type: "proxy", Edge: "user@my-laptop"})
		go func() {
			ended <- ServeBuildProxy(t.Context(), proto.Frame{Kind: proto.KindGateway, Payload: payload}, far, far, directory, func(edge string) { lost <- edge })
		}()
		if ready, err := read(near); err != nil || ready.Type != "ready" {
			t.Fatalf("%+v %v", ready, err)
		}
		if err := write(near, message{Type: "window"}); err != nil { // read once the proxy is registered
			t.Fatal(err)
		}
		return func() { near.Close(); _ = within(t, "proxy session", ended) }
	}
	endOld, endNew := open(), open()
	endOld()
	if len(lost) != 0 {
		t.Error("the edge was told it has no proxy while the new one works")
	}
	endNew()
	if len(lost) != 1 || <-lost != "user@my-laptop" {
		t.Error("the edge must be told once that its proxy ended")
	}
}
