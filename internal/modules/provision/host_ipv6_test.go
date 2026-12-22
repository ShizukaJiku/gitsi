package provision

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// The setup commands take the hosts the configuration takes. The bad port ends them right after that check: nothing connects.
func TestSetupAcceptsAnIPv6Hub(t *testing.T) {
	for host, want := range map[string]string{"2001:db8::1": "invalid port", "-oProxyCommand=x": "invalid host"} {
		args := []string{"-host=" + host, "-user", "ana", "-port", "70000"}
		edge, _, _ := cfgEnv(t, config.RoleEdge)
		if err := initCmd(t.Context(), edge, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("setup edge %s: %v, want %q", host, err, want)
		}
		hub, _, _ := cfgEnv(t, config.RoleHub)
		if err := setupMoveCmd(t.Context(), hub, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("setup move %s: %v, want %q", host, err, want)
		}
	}
}
