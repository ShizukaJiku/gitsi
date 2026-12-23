package app

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/machines"
)

// A hub that does not answer stops the commands that go straight to its ssh before they start, with nothing to follow.
func TestADirectCommandAsksWhereTheHubIsFirst(t *testing.T) {
	setRole(t, config.RoleEdge)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	err = cfg.Update(func(c *config.Config) error {
		c.Hub = config.Hub{Host: "127.0.0.1", User: "ana", Port: 1} // nothing listens there
		c.Policy.AllowExec = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	code, _, errs := run(t, "run", "hostname")
	if code != fault.Unreachable.ExitCode() || strings.Contains(errs, "The hub is") {
		t.Fatalf("exit %d: %s", code, errs)
	}

	// a machine the hub introduced is reached without the hub
	if code, _, _ := run(t, "connect", "pc"); code != fault.Unreachable.ExitCode() {
		t.Fatalf("an unknown machine is asked of the hub: exit %d", code)
	}
	pc := machines.Machine{ID: strings.Repeat("a", 32), Alias: "pc", Name: "ana@PC", Reserve: machines.Reserve{
		Reserve: config.Reserve{Host: "127.0.0.1", Port: 1}, User: "ana", HostKey: "SHA256:" + strings.Repeat("A", 43)}}
	if _, err := machines.KeepReserves([]machines.Machine{pc}); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run(t, "connect", "pc"); code != 1 || !strings.Contains(errs, "connect needs a terminal") {
		t.Fatalf("it asked the hub, which is off: exit %d: %s", code, errs)
	}
}
