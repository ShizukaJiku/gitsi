package gateway

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadNetworksRejectsInvalidDefinitions(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"malformed JSON", "{"},
		{"null", "null"},
		{"reserved loopback", `{"loopback":{"bind":"10.0.0.2","source":"10.0.0.0/24"}}`},
		{"invalid name", `{"bad/name":{"bind":"10.0.0.2","source":"10.0.0.0/24"}}`},
		{"invalid bind", `{"net":{"bind":"0.0.0.0","source":"10.0.0.0/24"}}`},
		{"outside subnet", `{"net":{"bind":"10.0.1.2","source":"10.0.0.0/24"}}`},
		{"host subnet", `{"net":{"bind":"10.0.0.2","source":"10.0.0.0/0"}}`},
		{"overlap", `{"a":{"bind":"10.0.0.2","source":"10.0.0.0/24"},"b":{"bind":"10.0.0.130","source":"10.0.0.128/25"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadNetworks(tc.raw); err == nil {
				t.Fatal("invalid network definition accepted")
			}
		})
	}
	valid, err := loadNetworks(`{"net":{"bind":"10.0.1.2","source":"10.0.1.0/24"}}`)
	if err != nil || valid["net"].Bind.String() != "10.0.1.2" || valid["loopback"].Bind.String() != "127.0.0.1" {
		t.Fatalf("valid networks = %#v, %v", valid, err)
	}
}

func TestLoadStateRejectsUnreadableAndInconsistentState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(path); err == nil {
		t.Fatal("malformed state accepted")
	}
	for _, body := range []string{`{"history":null,"trusted_edges":{}}`, `{"history":{},"trusted_edges":null}`, `{"current_revision":2,"history":{},"trusted_edges":{}}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadState(path); err == nil {
			t.Fatalf("inconsistent state accepted: %s", body)
		}
	}
	if _, err := loadState(dir); err == nil {
		t.Fatal("directory accepted as state file")
	}
	if _, err := loadState(filepath.Join(dir, "missing.json")); err != nil {
		t.Fatalf("missing optional state: %v", err)
	}
}

func TestValidateRejectsInvalidEntrySets(t *testing.T) {
	networks := map[string]network{"loopback": {Bind: mustAddr("127.0.0.1"), Source: mustPrefix("127.0.0.1/32")}, "lan": {Bind: mustAddr("10.0.0.2"), Source: mustPrefix("10.0.0.0/24")}}
	t.Run("edge listeners", func(t *testing.T) {
		cfg := empty()
		cfg.Listeners["listener"] = listener{}
		if err := validate(cfg, true, networks); err == nil || !strings.Contains(err.Error(), "only define targets") {
			t.Fatalf("edge listener validation = %v", err)
		}
	})
	t.Run("hub targets", func(t *testing.T) {
		cfg := empty()
		cfg.Targets["target"] = target{Address: "svc:80", Consumer: "app"}
		if err := validate(cfg, false, networks); err == nil || !strings.Contains(err.Error(), "only define listeners") {
			t.Fatalf("hub target validation = %v", err)
		}
	})
	t.Run("invalid edge target", func(t *testing.T) {
		cfg := empty()
		cfg.Targets["bad/name"] = target{Address: "not-an-address", Consumer: ""}
		if err := validate(cfg, true, networks); err == nil {
			t.Fatal("invalid edge target accepted")
		}
	})
	t.Run("unknown listener network", func(t *testing.T) {
		cfg := empty()
		cfg.Listeners["svc"] = listener{Port: 80, Network: "unknown", Consumer: "app", Active: "edge", Remote: endpoint{Edge: "edge", Target: "svc", Revision: 1}}
		if err := validate(cfg, false, networks); err == nil {
			t.Fatal("unknown listener network accepted")
		}
	})
	t.Run("invalid listener profile", func(t *testing.T) {
		cfg := empty()
		cfg.Listeners["svc"] = listener{Port: 80, Network: "lan", Consumer: "app", Active: "other", Remote: endpoint{Edge: "edge", Target: "svc", Revision: 1}}
		if err := validate(cfg, false, networks); err == nil {
			t.Fatal("invalid active profile accepted")
		}
	})
	t.Run("missing remote revision", func(t *testing.T) {
		cfg := empty()
		cfg.Listeners["svc"] = listener{Port: 80, Network: "lan", Consumer: "app", Active: "edge", Remote: endpoint{Edge: "edge", Target: "svc"}}
		if err := validate(cfg, false, networks); err == nil {
			t.Fatal("remote endpoint without a revision accepted")
		}
	})
}

func mustAddr(raw string) netip.Addr     { return netip.MustParseAddr(raw) }
func mustPrefix(raw string) netip.Prefix { return netip.MustParsePrefix(raw) }
