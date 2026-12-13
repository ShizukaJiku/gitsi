package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecordDeploymentHistory(t *testing.T) {
	item := Planned{Name: "api", Repo: "app", Compose: "app/api", Image: "app:latest"}
	plan := &Plan{Environment: "local", Components: []Planned{item}}
	oldImage := runningImage{ID: "sha256:old", Retained: "gitsi-devstack-history:old"}
	saved := previousDeployment{Effective: "effective-earlier", Tag: "gitsi-devstack-history:earlier"}
	for _, tc := range []struct {
		name         string
		imageID      string
		inspectFails bool
		touched      bool
		want         previousDeployment
	}{
		{name: "unchanged", imageID: oldImage.ID, touched: true, want: saved},
		{name: "changed", imageID: "sha256:new", touched: true, want: previousDeployment{Effective: "effective-current", Image: oldImage, Tag: oldImage.Retained}},
		{name: "untouched", want: saved},
		{name: "inspect failed", inspectFails: true, touched: true, want: saved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				calls++
				if !slices.Equal(args[len(args)-5:], []string{"image", "inspect", "--format", "{{.Id}}", item.Image}) {
					t.Fatalf("unexpected Docker command %v", args)
				}
				if tc.inspectFails {
					return nil, errors.New("daemon unavailable")
				}
				return []byte(tc.imageID + "\n"), nil
			}}
			id := e.identity(item)
			prior := State{
				Applied: plan, effective: "effective-current",
				change:   &transition{Images: map[string]runningImage{id: oldImage}, Touched: map[string]bool{id: tc.touched}},
				previous: map[string]previousDeployment{item.Name: saved},
			}
			history, err := e.recordDeployments(t.Context(), prior, plan, prior.effective)
			if tc.inspectFails {
				if err == nil || !strings.Contains(err.Error(), "cannot verify deployed image for undo") {
					t.Fatalf("unexpected inspect error %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			got := history[item.Name]
			if got.Effective != tc.want.Effective || got.Tag != tc.want.Tag || got.Image.ID != tc.want.Image.ID || got.Image.Retained != tc.want.Image.Retained {
				t.Fatalf("history entry %+v, want %+v", got, tc.want)
			}
			if (calls == 1) != tc.touched || calls > 1 {
				t.Fatalf("inspect calls = %d, touched = %v", calls, tc.touched)
			}
		})
	}
}

func TestDeploymentCleanupKeepsReferencedSnapshotsAndImages(t *testing.T) {
	work := t.TempDir()
	for _, dir := range []string{"effective-old", "effective-kept", "effective-current", "unrelated"} {
		if err := os.Mkdir(filepath.Join(work, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const oldTag = "gitsi-devstack-history:old"
	const keptTag = "gitsi-devstack-history:kept"
	var removed []string
	e := Engine{Work: work, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if !slices.Equal(args[len(args)-3:len(args)-1], []string{"image", "rm"}) {
			t.Fatalf("unexpected Docker command %v", args)
		}
		removed = append(removed, args[len(args)-1])
		return nil, nil
	}}
	from := State{effective: "effective-old", previous: map[string]previousDeployment{
		"old":      {Effective: "effective-old", Tag: oldTag},
		"shared":   {Effective: "effective-kept", Tag: keptTag},
		"external": {Effective: "unrelated", Tag: "external:latest"},
	}}
	to := State{effective: "effective-current", previous: map[string]previousDeployment{
		"shared": {Effective: "effective-kept", Tag: keptTag},
	}}
	e.releaseDeployments(t.Context(), from, to)
	if _, err := os.Stat(filepath.Join(work, "effective-old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old snapshot still present or inaccessible: %v", err)
	}
	for _, dir := range []string{"effective-kept", "effective-current", "unrelated"} {
		if _, err := os.Stat(filepath.Join(work, dir)); err != nil {
			t.Errorf("lost snapshot %s: %v", dir, err)
		}
	}
	if !slices.Equal(removed, []string{oldTag}) {
		t.Fatalf("removed images %v", removed)
	}
	e.releaseTransitionImages(t.Context(), &transition{Images: map[string]runningImage{
		"kept":     {Retained: keptTag},
		"unused":   {Retained: "gitsi-devstack-history:unused"},
		"untagged": {ID: "sha256:untagged"},
	}}, to.previous)
	if !slices.Equal(removed, []string{oldTag, "gitsi-devstack-history:unused"}) {
		t.Fatalf("removed transition images %v", removed)
	}
}

func TestComposeSnapshotRetainsOriginalServiceUntilHoldReleased(t *testing.T) {
	work := t.TempDir()
	const effective = "effective-current"
	dir := filepath.Join(work, effective)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const original = `{"image":"api:original"}`
	path := filepath.Join(dir, "app.json")
	if err := os.WriteFile(path, []byte(`{"services":{"api":`+original+`,"db":{"image":"db:current"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e := Engine{Work: work}
	component := Component{Group: "app", Service: "api"}
	for _, step := range []struct {
		image        string
		hold         bool
		wantDeclared string
	}{
		{"first", true, original},
		{"second", true, original},
		{"current", false, ""},
	} {
		model, err := e.readServiceModel(component, effective)
		if err != nil {
			t.Fatal(err)
		}
		image, err := json.Marshal("api:" + step.image)
		if err != nil {
			t.Fatal(err)
		}
		if err := model.write(dir, component, map[string]json.RawMessage{"image": image}, step.hold); err != nil {
			t.Fatal(err)
		}
		model, err = e.readServiceModel(component, effective)
		if err != nil {
			t.Fatal(err)
		}
		service, err := model.service("api")
		if err != nil || string(service["image"]) != string(image) || string(model.Declared["api"]) != step.wantDeclared {
			t.Fatalf("snapshot after %s: service %s, declared %s, error %v", step.image, model.Services["api"], model.Declared["api"], err)
		}
		if string(model.Services["db"]) != `{"image":"db:current"}` {
			t.Fatalf("unrelated service changed: %s", model.Services["db"])
		}
	}
}

func TestComposeSnapshotRejectsCorruptState(t *testing.T) {
	e := Engine{Work: t.TempDir()}
	component := Component{Group: "app", Service: "api"}
	for _, tc := range []struct{ name, data, want string }{
		{"document", `?`, "invalid character"},
		{"services", `{"services":[]}`, "cannot unmarshal"},
		{"declaration", `{"services":{"api":{}},"x-gitsi-declared-services":[]}`, "cannot unmarshal"},
		{"service absent", `{"services":{"db":{}}}`, "api is absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(e.Work, "app.json"), []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := e.readServiceModel(component, ""); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
