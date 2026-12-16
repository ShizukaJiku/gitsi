package devstackcmd

import (
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

// On an edge that is not the one on the VPN, doctor and up say which edge serves a destination instead of asking for its
// addresses here; this edge's own destinations, and those no edge ever took, keep asking for their values (#58).
func TestDoctorNamesTheEdgeThatServesADestination(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 45, 0, 0, time.Local)
	since := now.Add(-14 * time.Minute)
	p := devstack.Plan{Components: []devstack.Planned{{Name: "orders-db", Kind: "remote"}, {Name: "mine", Kind: "remote"}, {Name: "new", Kind: "remote"}, {Name: "api", Kind: "service"}}}
	name := func(c string) string { return gateway.DevstackListenerName("shop", c) }
	listeners := map[string]gatewayListener{
		name("orders-db"): {Ready: true, Edge: "ds-vpn", EdgeName: "me@vpn-laptop", Since: &since},
		name("mine"):      {Edge: "ds-me", EdgeName: "me@desk"},
	}
	missing := func(key, subject string) devstack.Finding {
		return devstack.Finding{Side: "edge", Level: "blocking", Key: key, Subject: subject, Message: key + " is missing"}
	}
	findings := []devstack.Finding{
		missing("SHOP_DEV_ORDERS_DB_ADDRESS", "orders-db"), missing("SHOP_DEV_ORDERS_DB_TLS", "orders-db"),
		missing("SHOP_DEV_MINE_ADDRESS", "mine"), missing("SHOP_DEV_NEW_ADDRESS", "new"),
		{Side: "hub", Level: "blocking", Key: "API_SECRET", Subject: "api", Message: "missing"},
	}
	got := servedElsewhere(findings, p, "shop", "ds-me", listeners, now)
	if len(got) != 4 {
		t.Fatalf("%d findings: %+v", len(got), got)
	}
	var orders devstack.Finding
	keys := map[string]bool{}
	for _, f := range got {
		if f.Subject == "orders-db" {
			orders = f
		}
		keys[f.Key] = true
	}
	if orders.Key != "" || !strings.Contains(orders.Message, "served by me@vpn-laptop since 10:31") || !strings.Contains(orders.Message, "run gitsi devstack up there") {
		t.Fatalf("orders-db: %+v", orders)
	}
	if keys["SHOP_DEV_ORDERS_DB_ADDRESS"] || !keys["SHOP_DEV_MINE_ADDRESS"] || !keys["SHOP_DEV_NEW_ADDRESS"] || !keys["API_SECRET"] {
		t.Fatalf("keys asked for: %v", keys)
	}
	var out strings.Builder
	printDoctor(&out, "shop", "dev", doctorReport(got, "shop", "dev"), nil)
	if strings.Contains(out.String(), "SHOP_DEV_ORDERS_DB") || !strings.Contains(out.String(), "On the edge: orders-db: served by me@vpn-laptop") {
		t.Fatalf("report:\n%s", out.String())
	}
}
