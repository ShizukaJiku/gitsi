package devstack

import "testing"

func TestDependencyKeyHelpAddsAddressAndKeepsDocumented(t *testing.T) {
	dep := Dependency{Keys: map[string]string{"EBANK_DEV_ORACLE_SERVICE": "the Oracle service name"}}
	help := dep.keyHelp("EBANK_DEV_ORACLE_ADDRESS")
	if help["EBANK_DEV_ORACLE_SERVICE"] != "the Oracle service name" {
		t.Errorf("documented key help lost: %q", help["EBANK_DEV_ORACLE_SERVICE"])
	}
	if help["EBANK_DEV_ORACLE_ADDRESS"] == "" {
		t.Error("the address variable got no automatic help")
	}
	// A documented address keeps the author's own text, not the automatic one.
	if got := (Dependency{Keys: map[string]string{"ADDR": "custom"}}).keyHelp("ADDR")["ADDR"]; got != "custom" {
		t.Errorf("documented address overwritten: %q", got)
	}
	// No documented keys and no address: nothing to describe.
	if (Dependency{}).keyHelp("") != nil {
		t.Error("no keys and no address should yield nil help")
	}
}
