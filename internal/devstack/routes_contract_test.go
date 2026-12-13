package devstack_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestLiveRoutesContract(t *testing.T) {
	for _, tc := range []struct {
		name, container, response, want string
		lookupErr                       error
	}{
		{name: "address available", container: "api-id", response: "192.0.2.2 gateway\n", want: "192.0.2.2"},
		{name: "consumer stopped", want: "cannot tell: the consumer is not running"},
		{name: "image lacks resolver utility", container: "api-id", lookupErr: errors.New("executable file not found"), want: "cannot tell: the image has no getent"},
		{name: "name unavailable", container: "api-id", lookupErr: errors.New("name not found"), want: "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := devstack.Engine{Source: t.TempDir(), Env: "dev", Private: map[string]string{"DB_TLS_NAME": "db.example.test"},
				Manifest: devstack.Manifest{
					Compose:    map[string]devstack.Group{"app": {Files: []string{"compose.yml"}}},
					Components: map[string]devstack.Component{"api": {Group: "app", Service: "api"}},
					Routing:    &devstack.Routing{Address: "gateway", Proxy: "gateway", Routes: map[string]devstack.Route{"db": {TLSNameVar: "DB_TLS_NAME"}}},
				}}
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				switch {
				case slices.Contains(args, "ps"):
					return []byte(tc.container), nil
				case slices.Contains(args, "getent"):
					if tc.container == "" || !slices.Contains(args, tc.container) {
						t.Fatalf("DNS query ran outside the consumer: %v", args)
					}
					return []byte(tc.response), tc.lookupErr
				default:
					t.Fatalf("unexpected route inspection action %v", args)
					return nil, nil
				}
			}
			plan := devstack.Plan{Components: []devstack.Planned{{Name: "db", Kind: "remote", Consumers: []string{"api", "removed"}}}}
			rows := e.LiveRoutes(t.Context(), plan)
			got := map[string]string{}
			for _, row := range rows {
				if row.Consumer != "api" || row.Destination != "db" {
					t.Fatalf("route attributed to the wrong service: %+v", row)
				}
				got[row.Name] = row.Resolves
			}
			if len(rows) != 2 || !maps.Equal(got, map[string]string{"gateway": tc.want, "db.example.test": tc.want}) {
				t.Fatalf("unexpected route status %+v", rows)
			}
		})
	}
}
