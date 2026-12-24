package devstack

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func saveModel(t *testing.T, e Engine, name, model string) string {
	t.Helper()
	writeFile(t, filepath.Join(e.Work, name, "sample.json"), model)
	return name
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// registered is the fixture with its project in a registered snapshot, as on a hub: each revision in its own folder.
func registered(t *testing.T, e Engine, digest string, files map[string]string) Engine {
	t.Helper()
	e.Source = filepath.Join(e.Work, "registry", "snapshots", digest)
	all := map[string]string{"api.yml": "api", "shared/a.yml": "a", "shared/deep/b.yml": "b", "data/rw.txt": "rw", "README.md": "one", "secret.txt": "s"}
	for name, body := range files {
		all[name] = body
	}
	for name, body := range all {
		writeFile(t, filepath.Join(e.Source, filepath.FromSlash(name)), body)
	}
	return e
}

// mountingModel is what `docker compose config --format json` gives for a project in source.
func mountingModel(t *testing.T, source, outside string) []byte {
	t.Helper()
	bind := func(path string, readOnly bool) map[string]any {
		mount := map[string]any{"type": "bind", "source": path, "target": "/x", "bind": map[string]any{"create_host_path": true}}
		if readOnly {
			mount["read_only"] = true
		}
		return mount
	}
	in := func(name string) string { return filepath.Join(source, filepath.FromSlash(name)) }
	raw, err := json.Marshal(map[string]any{
		"name": "sample",
		"services": map[string]any{
			"api": map[string]any{"image": "api", "build": map[string]any{"context": source},
				"volumes": []any{bind(in("api.yml"), true), bind(in("shared"), true), bind(outside, true)}},
			"db": map[string]any{"image": "db", "volumes": []any{bind(in("shared"), true), bind(in("data"), false),
				map[string]any{"type": "volume", "source": "data", "target": "/d"}}},
		},
		"secrets": map[string]any{"key": map[string]any{"name": "key", "file": in("secret.txt")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMountsFollowTheirContentNotTheProjectRevision(t *testing.T) {
	base := fixture(t)
	outside := filepath.Join(t.TempDir(), "own.crt")
	writeFile(t, outside, "crt")
	render := func(digest string, files map[string]string, place bool) (map[string]string, string) {
		t.Helper()
		e := registered(t, base, strings.Repeat(digest, 64), files)
		model := mountingModel(t, e.Source, outside)
		out, err := e.contentMounts(model, place)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Services map[string]json.RawMessage
			Secrets  json.RawMessage
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		drop := func(raw json.RawMessage) string { // the build context and what is written follow the folder, on purpose
			var service map[string]any
			_ = json.Unmarshal(raw, &service)
			delete(service, "build")
			volumes, _ := service["volumes"].([]any)
			service["volumes"] = slices.DeleteFunc(volumes, func(v any) bool {
				m := v.(map[string]any)
				if m["type"] == "bind" && m["read_only"] == nil {
					if rel, ok := relativeTo(filepath.Join(e.Work, "data"), m["source"].(string)); !ok || filepath.Base(rel) != "data" {
						t.Errorf("a writable mount depends on the revision: %v", m["source"])
					}
					return true
				}
				return false
			})
			return fingerprint(service)
		}
		return map[string]string{"api": drop(doc.Services["api"]), "db": drop(doc.Services["db"]), "secrets": string(doc.Secrets)},
			e.readEffectiveGroup(model).digest
	}
	one, _ := render("a", nil, false)
	if _, err := os.Stat(filepath.Join(base.Work, "mounts")); !os.IsNotExist(err) {
		t.Fatalf("working out the paths wrote something: %v", err)
	}
	if placed, _ := render("a", nil, true); fingerprint(placed) != fingerprint(one) {
		t.Fatal("what is planned and what is deployed differ")
	}
	for name, c := range map[string]struct {
		files   map[string]string
		changed []string
	}{
		"b": {map[string]string{"README.md": "two"}, nil},
		"c": {map[string]string{"api.yml": "new"}, []string{"api"}},
		"d": {map[string]string{"shared/deep/b.yml": "new"}, []string{"api", "db"}},
		"e": {map[string]string{"secret.txt": "new"}, []string{"secrets"}},
	} {
		got, _ := render(name, c.files, true)
		for _, part := range []string{"api", "db", "secrets"} {
			if changed := got[part] != one[part]; changed != slices.Contains(c.changed, part) {
				t.Errorf("%v: %s changed=%v", c.files, part, changed)
			}
		}
	}

	// the copies hold what the project had
	e := registered(t, base, strings.Repeat("a", 64), nil)
	dest, err := e.contentMount(filepath.Join(e.Source, "shared"), true)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "deep", "b.yml")); err != nil || string(data) != "b" {
		t.Fatalf("copied mount = %q, %v", data, err)
	}
	if whole, err := e.contentMount(e.Source, false); err != nil || filepath.Base(whole) != "project" {
		t.Fatalf("the whole project = %q, %v", whole, err)
	}

	// a project used from its own folder keeps its paths
	local := base
	model := mountingModel(t, local.Source, outside)
	if out, err := local.contentMounts(model, true); err != nil || string(out) != string(model) {
		t.Fatalf("a local project was rewritten: %v", err)
	}
}

func TestGroupDigestIgnoresWhereTheProjectIs(t *testing.T) {
	base := fixture(t)
	digest := func(revision, readme, image string) string {
		e := registered(t, base, strings.Repeat(revision, 64), map[string]string{"README.md": readme})
		api := map[string]any{"image": image, "build": map[string]any{"context": e.Source}, "volumes": []any{
			map[string]any{"type": "bind", "source": filepath.Join(e.Source, "api.yml"), "target": "/x", "read_only": true}}}
		raw, err := json.Marshal(map[string]any{"services": map[string]any{"api": api}})
		if err != nil {
			t.Fatal(err)
		}
		return e.readEffectiveGroup(raw).digest
	}
	one := digest("a", "one", "api")
	if one == "" || digest("b", "two", "api") != one {
		t.Error("a file nobody mounts changed the group")
	}
	if digest("c", "one", "other") == one {
		t.Error("another image did not change the group")
	}
	if base.readEffectiveGroup([]byte("not json")).digest != "" {
		t.Error("a model that cannot be read must never match")
	}
}

func TestJobsRunAgainOnlyWhenTheirOwnDefinitionChanges(t *testing.T) {
	e := fixture(t)
	runs := 0
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "run") {
			runs++
		}
		return nil, nil
	}
	item := Planned{Name: "api", Kind: "job", Compose: "sample/api"}
	s := State{Jobs: map[string]string{}, Builds: map[string]string{}}
	step := func(name, source, model string, want int) {
		t.Helper()
		e.Source = source // another revision of the project
		if err := e.start(t.Context(), item, &s, false, saveModel(t, e, "effective-"+name, model)); err != nil {
			t.Fatal(err)
		}
		if runs != want {
			t.Fatalf("%s: ran %d times, want %d", name, runs, want)
		}
	}
	model := `{"services":{"api":{"build":{"context":"one"},"environment":{"TOPICS":"a"}},"db":{"image":"one"}}}`
	step("first", "one", model, 1)
	step("same", "one", model, 1)
	step("unrelated", "two", strings.NewReplacer(`"image":"one"`, `"image":"two"`, `"context":"one"`, `"context":"two"`).Replace(model), 1)
	step("its value", "two", strings.Replace(model, `"a"`, `"a,b"`, 1), 2)
	s.Builds["api"] = "rebuilt"
	step("its image", "two", strings.Replace(model, `"a"`, `"a,b"`, 1), 3)
}

func TestPruneKeepsTheMountsSomethingRefersTo(t *testing.T) {
	e := fixture(t)
	for _, name := range []string{"applied", "running", "unused"} {
		writeFile(t, filepath.Join(e.Work, "mounts", strings.Repeat(name[:1], 64), name), name)
	}
	saveModel(t, e, "effective-now", strings.Repeat("a", 64))
	fail := true
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "ps") {
			return []byte("id\n"), nil
		}
		if fail {
			return nil, os.ErrPermission
		}
		return []byte(strings.Repeat("r", 64)), nil
	}
	left := func() string {
		entries, _ := os.ReadDir(filepath.Join(e.Work, "mounts"))
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name()[:1])
		}
		return strings.Join(names, "")
	}
	e.pruneSnapshots(t.Context())
	if left() != "aru" {
		t.Fatalf("pruned without knowing what is mounted: %s", left())
	}
	fail = false
	e.pruneSnapshots(t.Context())
	if left() != "ar" {
		t.Fatalf("mounts left = %s, want the applied and the running", left())
	}
}

// What a container writes in a folder of the project outlives the project's edits, which reach it unless the container changed the file.
func TestWhatAContainerWritesOutlivesTheProjectsEdits(t *testing.T) {
	base := fixture(t)
	var said, ran []string
	base.Progress = func(line string) { said = append(said, line) }
	base.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		ran = append(ran, args[1])
		return []byte("c1\n"), nil
	}
	mount := func(digest string, files map[string]string) (folder, label string) {
		t.Helper()
		e := registered(t, base, strings.Repeat(digest, 64), files)
		out, err := e.contentMounts(mountingModel(t, e.Source, t.TempDir()), true)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Services map[string]struct {
				Volumes []struct {
					Source   string
					Type     string
					ReadOnly bool `json:"read_only"`
				}
				Labels map[string]string
			}
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		for _, v := range doc.Services["db"].Volumes {
			if v.Type == "bind" && !v.ReadOnly {
				folder = v.Source
			}
		}
		if doc.Services["api"].Labels != nil {
			t.Error("a service that writes nothing got the label")
		}
		return folder, doc.Services["db"].Labels[writtenLabel]
	}
	read := func(path string) string { b, _ := os.ReadFile(path); return string(b) }

	folder, first := mount("a", map[string]string{"data/seed.sql": "1", "data/gone.txt": "g"})
	if read(filepath.Join(folder, "rw.txt")) != "rw" || !slices.Equal(ran, []string{"ps", "stop", "start"}) {
		t.Fatal(folder, ran)
	}
	writeFile(t, filepath.Join(folder, "db", "rows"), "written")
	writeFile(t, filepath.Join(folder, "rw.txt"), "mine")
	if same, label := mount("b", map[string]string{"README.md": "two", "data/seed.sql": "1", "data/gone.txt": "g"}); same != folder || label != first {
		t.Fatal("an edit elsewhere recreates it", same, label)
	}
	same, label := mount("c", map[string]string{"data/seed.sql": "2", "data/rw.txt": "theirs"})
	if same != folder || label == first {
		t.Fatal(same, label)
	}
	for name, want := range map[string]string{"db/rows": "written", "rw.txt": "mine", "seed.sql": "2", "gone.txt": ""} {
		if got := read(filepath.Join(folder, filepath.FromSlash(name))); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if len(ran) != 3 || !strings.Contains(strings.Join(said, "\n"), "rw.txt changed in the project and in the container") {
		t.Fatal(ran, said)
	}
}
