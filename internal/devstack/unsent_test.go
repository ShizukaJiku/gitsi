package devstack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestUnsentMountsNamesWhatTheManifestLeavesOut(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	e.Source = filepath.Join(e.Work, "snapshots", "abc")
	e.Manifest.Files = []string{"init", "conf/app.yml"}
	left := filepath.Join(e.Source, "tls", "c.crt")
	if err := os.MkdirAll(left, 0o755); err != nil { // what Docker leaves there: it exists, and is still not the file
		t.Fatal(err)
	}
	var volumes []map[string]string
	for _, source := range []string{left, filepath.Join(e.Source, "init", "a.sql"), filepath.Join(e.Source, "conf"), filepath.Join(t.TempDir(), "data")} {
		volumes = append(volumes, map[string]string{"type": "bind", "source": source})
	}
	volumes = append(volumes, map[string]string{"type": "volume", "source": "db-data"})
	raw, err := json.Marshal(volumes)
	if err != nil {
		t.Fatal(err)
	}
	model := composeModel{Services: map[string]composeService{"api": {Volumes: raw}}}
	p := Plan{Components: []Planned{{Name: "api", Compose: "sample/api"}}, effectiveGroups: map[string]effectiveGroup{"sample": {model: model}}}
	want := "api mounts tls/c.crt, which the manifest does not include, so the hub does not have it: add it to files: in the manifest"
	if got := e.unsentMounts(p); len(got) != 1 || got[0] != want {
		t.Fatalf("%q", got)
	}
	e.Work = t.TempDir() // a project used from its own folder has every file
	if got := e.unsentMounts(p); got != nil {
		t.Fatalf("%q", got)
	}
}
