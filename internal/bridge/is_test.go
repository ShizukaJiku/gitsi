package bridge

import (
	"runtime"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestIs(t *testing.T) {
	hub, edge := config.Default(), config.Default()
	hub.Role, edge.Role = config.RoleHub, config.RoleEdge
	alias := edge.Hub.HostAlias()
	for url, want := range map[string][2]bool{ // on the hub, on an edge
		"https://github.com/o/r.git":      {},
		"git@github.com:o/r.git":          {},
		"ssh://git@github.com/o/r.git":    {},
		"":                                {},
		"file:///srv/r.git":               {true, false},
		"/srv/r.git":                      {true, false},
		"../r.git":                        {true, false},
		"C:/Users/me/r.git":               {runtime.GOOS == "windows", false},
		alias + ":repos/r.git":            {false, true},
		"ssh://me@" + alias + ":22/r.git": {false, true},
	} {
		if Is(hub, url) != want[0] || Is(edge, url) != want[1] {
			t.Errorf("%q: %v %v", url, Is(hub, url), Is(edge, url))
		}
	}
}
