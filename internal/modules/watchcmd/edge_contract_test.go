package watchcmd

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type watchGreetingTransport struct {
	transport.Transport
}

func (watchGreetingTransport) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_ = hub.Serve(ctx, proto.NewArmorReader(server), proto.NewArmorWriter(server),
			hub.Config{Agent: "old-hub", Caps: []string{"drop"}})
	}()
	return client, nil
}

func TestEdgeWatchReportsAnUnconfiguredOrOutdatedHub(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport transport.Transport
		want      fault.Kind
		message   string
	}{
		{name: "unconfigured", want: fault.NotConfigured, message: "no hub configured"},
		{name: "outdated", transport: watchGreetingTransport{}, want: fault.HubBinary, message: "does not offer watch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &syncBuffer{}
			env := &module.Env{Stdout: out, Stderr: io.Discard, Config: config.Default(), Transport: tc.transport}
			env.Config.Policy.Audit = false
			err := watchCmd(t.Context(), env, nil)
			var classified *fault.Error
			if !errors.As(err, &classified) || classified.Kind != tc.want {
				t.Fatalf("watch returned %v, want %v", err, tc.want)
			}
			log := out.String()
			if !strings.Contains(log, tc.message) || !strings.Contains(log, "watch stopped") || strings.Contains(log, "Retrying") {
				t.Fatalf("watch output %q", log)
			}
		})
	}
}
