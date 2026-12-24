package devstackcmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

func TestOldGatewayWarnsOnlyOfAContainerOnAnotherVersion(t *testing.T) {
	same, _ := json.Marshal(map[string]string{"version": version.Version})
	container := &devstack.Routing{Gateway: "shop-gateway"}
	for _, c := range []struct {
		routing *devstack.Routing
		status  string
		want    string
	}{
		{container, string(same), ""},
		{container, `{"version":"4.2.0"}`, "shop-gateway runs gitsi 4.2.0"},
		{container, `{"role":"hub"}`, "older than 5.1.0"},
		{&devstack.Routing{}, `{"version":"4.2.0"}`, ""},                           // the hub's own: up replaces it
		{&devstack.Routing{Address: "gitsi"}, `{"version":"4.2.0"}`, "restart it"}, // the user's: up leaves it running
		{nil, `{}`, ""},
	} {
		got := oldGateway(c.routing, json.RawMessage(c.status))
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v %s = %q, want %q", c.routing, c.status, got, c.want)
		}
	}
}
