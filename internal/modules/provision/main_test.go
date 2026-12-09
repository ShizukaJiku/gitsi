package provision

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

// No test in this package touches the user's real profile.
func TestMain(m *testing.M) { testhome.Run(m) }

// persist saves a configuration built in memory, as setup would have left it: commands change the file on disk, not a copy.
func persist(t *testing.T, c *config.Config) {
	t.Helper()
	want := *c
	if err := c.Update(func(d *config.Config) error { *d = want; return nil }); err != nil {
		t.Fatal(err)
	}
}
