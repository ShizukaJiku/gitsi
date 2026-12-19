package provision

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// -port goes to the configuration and the firewall rule: 0 to 65535, refused before anything changes.
func TestSetupPortBounds(t *testing.T) {
	for port, ok := range map[int]bool{-1: false, 0: true, 65535: true, 65536: false} {
		env, _, _ := cfgEnv(t, config.RoleHub) // a hub that does not confirm stops right after the checks
		err := initCmd(context.Background(), env, []string{"-host", "192.0.2.2", "-user", "ana", "-port", strconv.Itoa(port)})
		if err == nil || strings.Contains(err.Error(), "invalid port") == ok {
			t.Errorf("setup edge -port %d: %v", port, err)
		}
		env, _, _ = cfgEnv(t, config.RoleHub) // the loopback refusal comes right after the port check
		err = setupMoveCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-user", "ana", "-port", strconv.Itoa(port)})
		if err == nil || strings.Contains(err.Error(), "invalid port") == ok {
			t.Errorf("setup move -port %d: %v", port, err)
		}
	}
}

func TestEdgeRemovalRefusesARulePortOutOfRange(t *testing.T) {
	for _, port := range []string{"0", "65536"} {
		h := newTestHub(t)
		h.admit(t, "ana@pc", "192.0.2.8", keyA)
		h.admit(t, "ana@laptop", "192.0.2.9", keyB)
		h.sys.port = port
		if err := h.edges("rm", "ana@pc"); err == nil || !strings.Contains(err.Error(), "is not a number") {
			t.Errorf("rule port %s: %v", port, err)
		}
	}
}
