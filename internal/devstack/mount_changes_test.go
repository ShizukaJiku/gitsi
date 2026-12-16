package devstack

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// When a container is recreated because a folder it mounts changed, the reason names the files that changed in it, so the
// project can mount only what each container reads (#61).
func TestRecreateReasonNamesTheFilesThatChangedInAMount(t *testing.T) {
	base := fixture(t)
	mount := func(e Engine, place bool) json.RawMessage {
		t.Helper()
		dest, err := e.contentMount(filepath.Join(e.Source, "shared"), place)
		if err != nil || dest == "" {
			t.Fatalf("%q %v", dest, err)
		}
		raw, _ := json.Marshal([]map[string]any{{"type": "bind", "source": dest, "target": "/etc/app", "read_only": true}})
		return raw
	}
	before := registered(t, base, strings.Repeat("a", 64), nil)
	old := mount(before, true) // what the running container was created from
	now := registered(t, base, strings.Repeat("b", 64), map[string]string{
		"shared/deep/b.yml": "b changed",
		"shared/new.yml":    "new",
	})
	reason := now.differences(map[string]json.RawMessage{"volumes": old}, map[string]json.RawMessage{"volumes": mount(now, false)}, "fallback")
	if reason != "mounts /etc/app (changed: deep/b.yml, new.yml)" {
		t.Fatalf("reason = %q", reason)
	}

	// a copy made by an earlier version has no record of where it came from: the reason stays the target
	legacy := json.RawMessage(`[{"type":"bind","source":"/elsewhere/shared","target":"/etc/app","read_only":true}]`)
	if got := now.differences(map[string]json.RawMessage{"volumes": legacy}, map[string]json.RawMessage{"volumes": mount(now, false)}, "fallback"); got != "mounts /etc/app" {
		t.Fatalf("without the record: %q", got)
	}
}
