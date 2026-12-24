package devstackcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

// What stop -force turned off is not checked: its destination is often why it was stopped.
func TestEdgeDoctorSkipsWhatWasStoppedByForce(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop",
		Environments: map[string]devstack.Environment{"dev": {Targets: map[string]devstack.Target{"payments": {Protocol: "tcp", AddressVar: "PAYMENTS_ADDRESS_UNSET", Port: 19121}}}},
		Components:   map[string]devstack.Component{"orders": {Kind: "virtual", Requires: []string{"payments"}}, "payments": {Kind: "virtual"}}}}
	doctor := func(state devstack.State) (string, error) {
		h := &hubFake{ops: map[string]hubop.Handler{"devstack.status": answer(state), "devstack.doctor": answer([]devstack.Finding{})}}
		env, stdout, stderr := edgeEnv(h)
		env.Quiet = true
		err := (mod{}).distributed(t.Context(), env, "doctor", "", "0123456789abcdef", e, []string{"orders"}, false, fixMode{}, updateMode{}, false, false, false)
		return stdout.String() + stderr.String(), err
	}
	applied := &devstack.Plan{Environment: "dev", Requested: []string{"orders"}}
	if out, err := doctor(devstack.State{Applied: applied}); err == nil || !strings.Contains(out, "PAYMENTS_ADDRESS_UNSET") {
		t.Fatalf("the destination in use is checked: %v %q", err, out)
	}
	if out, err := doctor(devstack.State{Applied: applied, Off: []string{"payments"}, Without: []string{"payments"}}); err != nil || strings.Contains(out, "PAYMENTS_ADDRESS_UNSET") {
		t.Fatalf("what is off is not: %v %q", err, out)
	}
}
