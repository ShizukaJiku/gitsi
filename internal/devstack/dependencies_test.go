package devstack

import (
	"strings"
	"testing"
)

func TestDependencyKeyHelpAddsAddressAndKeepsDocumented(t *testing.T) {
	dep := Dependency{Keys: map[string]string{"SHOP_DEV_ORACLE_SERVICE": "the Oracle service name"}}
	help := dep.keyHelp("SHOP_DEV_ORACLE_ADDRESS", "")
	if help["SHOP_DEV_ORACLE_SERVICE"] != "the Oracle service name" {
		t.Errorf("documented key help lost: %q", help["SHOP_DEV_ORACLE_SERVICE"])
	}
	if help["SHOP_DEV_ORACLE_ADDRESS"] == "" {
		t.Error("the address variable got no automatic help")
	}
	// A documented address keeps the author's own text, not the automatic one.
	if got := (Dependency{Keys: map[string]string{"ADDR": "custom"}}).keyHelp("ADDR", "")["ADDR"]; got != "custom" {
		t.Errorf("documented address overwritten: %q", got)
	}
	// No documented keys and no address: nothing to describe.
	if (Dependency{}).keyHelp("", "") != nil {
		t.Error("no keys and no address should yield nil help")
	}
}

// A profile served by a provider needs a free loopback address on the edge, not a remote host (#57).
func TestDependencyKeyHelpForAProviderAsksForALoopbackAddress(t *testing.T) {
	got := (Dependency{}).keyHelp("SHOP_DEV_TOKEN_ADDRESS", "azd-token")["SHOP_DEV_TOKEN_ADDRESS"]
	if !strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "azd-token") || strings.Contains(got, "VPN") {
		t.Fatalf("%q", got)
	}
}
