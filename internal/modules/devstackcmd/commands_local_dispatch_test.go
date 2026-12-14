package devstackcmd

import (
	"strings"
	"testing"
)

func TestRunDispatchesDoctorRoutesAndWatch(t *testing.T) {
	manifest := writeRunContractManifest(t, "local")
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	m := New(nil).(mod)
	env := runContractEnv()
	args := []string{"--manifest", manifest}

	if err := m.run(t.Context(), env, "doctor", true, true, args); err != nil {
		t.Fatalf("doctor: %v", err)
	}

	if err := m.run(t.Context(), env, "routes", false, false, args); err == nil || !strings.Contains(err.Error(), "nothing is applied") {
		t.Fatalf("routes without applied state = %v", err)
	}

	if err := m.run(t.Context(), env, "watch", false, false, args); err == nil || !strings.Contains(err.Error(), "requires the hub's mirror directory") {
		t.Fatalf("watch without hub bridge = %v", err)
	}
}
