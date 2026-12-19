package doctor

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// Two runs of check with the same configuration can be compared.
func TestEnabledFeaturesAreListedInOrder(t *testing.T) {
	cfg := config.Default()
	cfg.Policy = config.Policy{AllowSend: true, AllowTake: true, AllowServices: true, AllowExec: true, AllowClip: true}
	for range 20 {
		var rs []Result
		policyChecks(cfg, &rs)
		if len(rs) != 1 || rs[0].Detail != "enabled: clip, exec, send, services, take" {
			t.Fatalf("%+v", rs)
		}
	}
}
