package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type proxySessionTransport struct {
	*hubFake
	config hub.Config
	result chan error
}

func (f proxySessionTransport) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		f.result <- hub.Serve(ctx, proto.NewArmorReader(server), proto.NewArmorWriter(server), f.config)
	}()
	return client, nil
}

type proxyTestHandler string

func (proxyTestHandler) TakesOver(kind proto.Kind) bool { return kind == proto.KindGateway }

func (proxyTestHandler) Handle(context.Context, proto.Frame, io.Writer) error {
	return errors.New("expected a proxy session")
}

func (h proxyTestHandler) HandleSession(ctx context.Context, frame proto.Frame, in io.Reader, out io.Writer) error {
	if !gateway.IsProxyRequest(frame) {
		return errors.New("expected a build proxy request")
	}
	return gateway.ServeBuildProxy(ctx, frame, in, out, string(h))
}

func TestBuildProxyRegistersSharedDestinationsAndHidesCredentialsFromListings(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("GITSI_GATEWAY_DIR", root)
	state := `{"current_revision":1,"history":{"1":{"targets":{"mirror":{"address":"repo.test:443","consumer":"build"},"db":{"address":"db.test:5432","consumer":"app"}}}},"trusted_edges":{}}`
	if err := os.WriteFile(filepath.Join(root, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := cfg.Update(func(saved *config.Config) error {
		saved.Policy.AllowGateway = true
		saved.Policy.Audit = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	fake := &hubFake{}
	env, stdout, stderr := edgeEnv(fake)
	env.Config = cfg
	tr := proxySessionTransport{hubFake: fake, config: hub.Config{Agent: "proxy-test", Caps: []string{gateway.ProxyCapability}, Handler: proxyTestHandler(root)}, result: make(chan error, 1)}
	env.Transport = tr
	address, stop, err := buildProxy(t.Context(), env, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopAndWait := sync.OnceFunc(func() {
		stop()
		select {
		case err := <-tr.result:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("the proxy session did not close")
		}
	})
	defer stopAndWait()
	if !proxyURL.MatchString(address) || !strings.Contains(stderr.String(), "1 destinations") {
		t.Fatalf("unexpected proxy address or diagnostic %q", stderr.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		registered, err := hubProxy(localEdge())
		if err == nil && registered == address {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub did not report the shared proxy: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	env.JSON = true
	if err := proxies(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	var list []gateway.ProxyInfo
	if err := json.Unmarshal(stdout.Bytes(), &list); err != nil || len(list) != 1 ||
		len(list[0].Hosts) != 1 || list[0].Hosts[0] != "repo.test:443" || list[0].URL != "" {
		t.Fatalf("proxy listing has wrong destinations or exposed credentials: %v", err)
	}
	stopAndWait()
	if _, err := hubProxy(localEdge()); err == nil {
		t.Fatal("the closed shared proxy remains available")
	}
}
