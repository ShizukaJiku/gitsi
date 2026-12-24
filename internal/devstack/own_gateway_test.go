package devstack

import (
	"strings"
	"testing"
)

// With no gateway in routing, the hub's gateway is gitsi itself: it listens on the loopback, which a container reaches by the
// name Docker Desktop gives the host.
func TestRoutingWithoutAGatewayUsesTheHubsOwn(t *testing.T) {
	deps := `,"dependencies":{"mq":{"listen":19192,"check":{"kind":"tcp"},"dev":{"address":"MQ_ADDR"}}}`
	for _, c := range []struct{ routing, address, network string }{
		{`"proxy":"proxy","routes":{}`, hostAddress, "loopback"},
		{`"proxy":"proxy","connect_network":"bridge","routes":{}`, hostAddress, "loopback"},
		{`"proxy":"proxy","gateway":"gw","address":"gitsi","connect_network":"net","routes":{}`, "gitsi", "net"},
		{`"proxy":"proxy","address":"gitsi","connect_network":"net","routes":{}`, "gitsi", "net"}, // its own networks in GITSI_GATEWAY_NETWORKS
	} {
		m, err := readJSON(t, manifestWith(`{}`, `,"routing":{`+c.routing+`}`+deps))
		if err != nil {
			t.Fatalf("%s: %v", c.routing, err)
		}
		if got := m.Environments["dev"].Targets["mq"].Network; m.Routing.Address != c.address || got != c.network {
			t.Errorf("%s: address %q network %q", c.routing, m.Routing.Address, got)
		}
	}
	explicit := `,"routing":{"proxy":"proxy","routes":{}}`
	m, err := readJSON(t, strings.Replace(manifestWith(`{"targets":{"app":{"address_var":"APP_ADDR","port":19001}}}`, explicit), `"uses":["mq"]`, `"uses":[]`, 1))
	if err != nil || m.Environments["dev"].Targets["app"].Network != "loopback" {
		t.Fatalf("%+v %v", m.Environments["dev"].Targets, err)
	}
}

// Every project without a gateway of its own shares the hub's, so the same dependency gets another port in another project.
func TestTheSharedGatewayGivesEachProjectItsOwnPorts(t *testing.T) {
	port := func(routing, project string) int {
		body := strings.Replace(manifestWith(`{}`, `,"routing":{`+routing+`},"dependencies":{"mq":{"check":{"kind":"tcp"},"dev":{"address":"MQ_ADDR"}}}`), `"project":"p"`, `"project":"`+project+`"`, 1)
		m, err := readJSON(t, body)
		if err != nil || m.Project != project {
			t.Fatalf("%q %v", m.Project, err)
		}
		return m.Environments["dev"].Targets["mq"].Port
	}
	if a, b := port(`"proxy":"proxy","routes":{}`, "my-shop"), port(`"proxy":"proxy","routes":{}`, "my-billing"); a == b {
		t.Errorf("both listen on %d", a)
	}
	own := `"proxy":"proxy","gateway":"gw","address":"gitsi","connect_network":"net","routes":{}`
	if a, b := port(own, "my-shop"), port(own, "my-billing"); a != b {
		t.Errorf("a gateway of the project keeps its ports: %d and %d", a, b)
	}
}
