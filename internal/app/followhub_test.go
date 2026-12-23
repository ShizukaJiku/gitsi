package app

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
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
}
