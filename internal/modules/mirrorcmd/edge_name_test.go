package mirrorcmd

import (
	"os"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// Linux and macOS have no USERNAME or COMPUTERNAME: the mirror report must still carry the name watch gives the edge.
func TestEdgeNameIsWatchsWithoutWindowsVariables(t *testing.T) {
	t.Setenv("USERNAME", "")
	t.Setenv("COMPUTERNAME", "")
	t.Setenv("USER", "ana")
	host, _ := os.Hostname()
	if !watch.ValidIdentity(host) {
		t.Skip("this machine's name is not a valid identity")
	}
	if got := edgeName(); got != "ana@"+host {
		t.Fatalf("%q", got)
	}
}
