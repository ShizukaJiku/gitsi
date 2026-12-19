package watch

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/ident"
)

// A domain user name holds an '@': what this edge calls itself is accepted by every part of the hub.
func TestLocalIdentityIsValidEverywhere(t *testing.T) {
	t.Setenv("COMPUTERNAME", "host")
	t.Setenv("USERNAME", "jdoe@corp.example")
	machine, user := LocalIdentity()
	if !ident.Valid(user+"@"+machine) || user != "jdoe.corp.example" {
		t.Fatalf("%q@%q", user, machine)
	}
}
