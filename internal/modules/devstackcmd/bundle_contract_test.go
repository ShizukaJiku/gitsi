package devstackcmd

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type bundleTransport struct {
	*hubFake
	store *mailbox.Store
}

func (f bundleTransport) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	edge, server := net.Pipe()
	go func() {
		defer server.Close()
		_ = hub.Serve(ctx, proto.NewArmorReader(server), proto.NewArmorWriter(server), hub.Config{
			Agent: "devstack-test", Caps: []string{mailbox.CapDrop}, Handler: &mailbox.Handler{Store: f.store},
		})
	}()
	return edge, nil
}

func TestSendBundlePublishesAnExtractableProjectArchive(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		forPlan  bool
		fileStem string
	}{
		{name: "plan", forPlan: true, fileStem: "devstack-plan-"},
		{name: "deployment", fileStem: "devstack-project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &mailbox.Store{Root: t.TempDir()}
			fake := &hubFake{}
			env, _, _ := edgeEnv(fake)
			env.Config.Policy.Audit = false
			env.Transport = bundleTransport{hubFake: fake, store: store}
			id, err := sendBundle(t.Context(), env, source, manifest, tc.forPlan)
			if err != nil {
				t.Fatal(err)
			}
			item, err := store.Find(mailbox.Inbox, id)
			if err != nil || item.Kind != mailbox.Dir || item.Enc != mailbox.EncGzip || !strings.HasPrefix(item.Name, tc.fileStem) {
				t.Fatalf("uploaded item %+v, error %v", item, err)
			}
			var unpacked string
			if tc.forPlan {
				dir, cleanup, err := devstack.PlanBundle(store, id)
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				unpacked = dir
			} else {
				unpacked, err = devstack.InstallBundle(t.TempDir(), store, id)
				if err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.ReadFile(filepath.Join(unpacked, "devstack.yml")); err != nil || string(got) != content {
				t.Fatalf("unpacked manifest %q, error %v", got, err)
			}
		})
	}
}
