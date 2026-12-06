package gateway

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func TestMain(m *testing.M) { testhome.Run(m) }

func TestListenerNetworksKeepConsumerIdentityDistinct(t *testing.T) {
	networks, err := loadNetworks(`{"a":{"bind":"10.11.1.5","source":"10.11.1.0/24"}}`)
	if err != nil {
		t.Fatal(err)
	}
	first := listener{Port: 9000, Network: "a", Consumer: "client", Active: "local",
		Local: endpoint{Address: "svc-local:9000"}, Remote: endpoint{Edge: "edge", Target: "svc", Revision: 1}}
	second := first
	second.Port, second.Consumer = 5432, "accounts"
	cfg := empty()
	cfg.Listeners["one"], cfg.Listeners["two"] = first, second
	if err := validate(cfg, false, networks); err == nil || !strings.Contains(err.Error(), "single consumer") {
		t.Fatalf("shared network was allowed to identify different consumers: %v", err)
	}
}

func TestEdgeDoesNotRepublishWithdrawnRevisions(t *testing.T) {
	cfg := empty()
	cfg.Targets["svc"] = target{Address: "127.0.0.1:5553", Consumer: "app"}
	r := runtime{state: state{}.publish(cfg)}
	second := copyConfig(cfg)
	second.Targets["svc"] = target{Address: "127.0.0.1:5554", Consumer: "app"}
	r.state = r.state.publish(second)
	if got := r.offer("svc").Revisions; len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("target must keep its eligible history: %v", got)
	}
	r.state = r.state.publish(empty()).publish(second)
	if got := r.offer("svc").Revisions; len(got) != 1 || got[0] != 4 {
		t.Fatalf("withdrawn revisions were republished: %v", got)
	}
	if _, err := r.resolveTarget(openRequest{ID: "request", Target: "svc", Revision: 2, Consumer: "app"}); err == nil {
		t.Fatal("edge dialed a withdrawn revision")
	}
}
