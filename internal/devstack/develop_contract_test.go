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

func TestRetainDevelopmentOnCompatibleApply(t *testing.T) {
	item := Planned{Name: "api", Repo: "app", Kind: "service", Compose: "app/api", Image: "app:latest"}
	held := ServiceVersion{Hold: true, DebugPort: 5005, Commit: "held-commit"}
	applied := &Plan{
		Environment: "local",
		Components:  []Planned{item},
		Services:    map[string]ServiceVersion{"api": held},
	}
	for _, tc := range []struct {
		name, profile, image, debug string
		worktrees                   map[string]string
		wantHold, wantError         bool
	}{
		{name: "compatible", profile: "local", image: item.Image, debug: "jvm", wantHold: true},
		{name: "new environment", profile: "dev", image: item.Image, debug: "jvm"},
		{name: "explicit worktree", profile: "local", image: item.Image, debug: "jvm", worktrees: map[string]string{"app": "replacement"}},
		{name: "changed image", profile: "local", image: "app:new", debug: "jvm", wantError: true},
		{name: "removed debugging", profile: "local", image: item.Image, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Engine{Manifest: Manifest{Components: map[string]Component{"api": {Debug: tc.debug}}}, Worktrees: tc.worktrees}
			current := item
			current.Image = tc.image
			next := &Plan{Environment: tc.profile, Components: []Planned{current}}
			err := e.retainDevelopment(next, applied, e)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "run devstack follow") {
					t.Fatalf("expected the held service to block apply, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			version, exists := next.Services[item.Name]
			if exists != tc.wantHold || tc.wantHold && (version.Commit != held.Commit || !version.Hold || version.DebugPort != held.DebugPort) {
				t.Fatalf("held service = %+v, exists = %v", version, exists)
			}
		})
	}
}

func TestValidateHeldImagesRequiresTheRecordedImage(t *testing.T) {
	item := Planned{Name: "api", Compose: "app/api", Image: "app:latest"}
	p := Plan{Components: []Planned{item, {Name: "ordinary"}}, Services: map[string]ServiceVersion{"api": {Hold: true}}}
	for _, tc := range []struct {
		name, recorded, inspected string
		runErr                    error
		wantSuccess               bool
	}{
		{name: "same image", recorded: "sha256:old", inspected: "sha256:old\n", wantSuccess: true},
		{name: "missing recorded image", inspected: "sha256:old"},
		{name: "different image", recorded: "sha256:old", inspected: "sha256:new"},
		{name: "daemon unavailable", recorded: "sha256:old", runErr: errors.New("Docker unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				calls++
				if args[len(args)-1] != item.Image {
					t.Fatalf("inspected the wrong service: %v", args)
				}
				return []byte(tc.inspected), tc.runErr
			}}
			change := &transition{Images: map[string]runningImage{e.identity(item): {ID: tc.recorded}}}
			err := e.validateHeldImages(t.Context(), p, change)
			if tc.wantSuccess && err != nil || !tc.wantSuccess && (err == nil || !strings.Contains(err.Error(), "held container image changed or is missing")) {
				t.Fatalf("validation returned %v", err)
			}
			if calls != 1 {
				t.Fatalf("inspect calls = %d", calls)
			}
		})
	}
}

func TestDevelopUndoRestoresThePreviousImageAndComposeModel(t *testing.T) {
	e := fixture(t)
	const current = "effective-current"
	const previous = "effective-previous"
	const olderImage = "sha256:previous"
	const currentImage = "sha256:current"
	const imageRef = "fixture/api"
	e.Manifest.Components["api"] = Component{Group: "sample", Service: "api", Build: &Build{}}
	e.Manifest.Repositories = map[string]Repository{"app": {Branch: "main"}}
	for snapshot, image := range map[string]string{current: "current", previous: "previous"} {
		dir := filepath.Join(e.Work, snapshot)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		model := `{"services":{"api":{"image":"fixture/api","environment":{"DEPLOYMENT":"` + image + `"}}}}`
		if err := os.WriteFile(filepath.Join(dir, "sample.json"), []byte(model), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	baseline, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Work, current, buildSourcesFile), baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	item := Planned{Name: "api", Repo: "app", Compose: "sample/api", Kind: "service", Image: imageRef}
	state := State{
		Applied:   &Plan{Project: e.Manifest.Project, Environment: e.Env, Components: []Planned{item}},
		Source:    e.Source,
		effective: current,
		previous: map[string]previousDeployment{
			"api": {
				Effective: previous,
				Image:     runningImage{ID: olderImage, Reference: imageRef},
				Version:   ServiceVersion{Commit: "previous-commit", Branch: "main"},
				Tag:       "gitsi-devstack-history:previous",
			},
		},
	}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	var operations []string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[1] == "ps":
			return []byte("container-id\n"), nil
		case args[1] == "inspect":
			return []byte("api " + imageRef + " " + currentImage + " container-id\n"), nil
		case args[1] == "image" && args[2] == "tag":
			operations = append(operations, "tag "+args[3]+" "+args[4])
		case args[1] == "image" && args[2] == "inspect" && args[len(args)-1] == olderImage:
			operations = append(operations, "verify "+olderImage)
			return []byte(olderImage + "\n"), nil
		case args[1] == "compose" && slices.Contains(args, "ps"): // healthy
		case args[1] == "compose" && slices.Contains(args, "up"):
			operations = append(operations, "up")
			path := args[slices.Index(args, "-f")+1]
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			var cfg struct {
				Services map[string]struct{ Environment map[string]string }
			}
			if err := json.Unmarshal(data, &cfg); err != nil || cfg.Services["api"].Environment["DEPLOYMENT"] != "previous" {
				t.Fatalf("Compose did not receive the previous service model: %s, %v", data, err)
			}
		case args[1] == "image" && args[2] == "rm":
		default:
			t.Fatalf("unexpected command %v", args)
		}
		return nil, nil
	}
	got, err := e.Develop(t.Context(), Development{Action: "undo", Service: "api", Repository: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 4 || !strings.HasPrefix(operations[0], "tag "+currentImage+" gitsi-devstack-history:") ||
		!slices.Equal(operations[1:], []string{"verify " + olderImage, "tag " + olderImage + " " + imageRef, "up"}) {
		t.Fatalf("undo operations %v", operations)
	}
	version := got.Applied.Services["api"]
	if got.InProgress || got.Pending != nil || !version.Hold || version.Commit != "previous-commit" {
		t.Fatalf("unexpected final state %+v, version %+v", got, version)
	}
	saved, err := e.Status()
	if err != nil || saved.Applied.Services["api"].Commit != version.Commit || saved.effective != got.effective {
		t.Fatalf("persisted state %+v, error %v", saved, err)
	}
}

func TestHoldCarriesAppliedComposeConfigOrAddsJVMMapping(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	component := e.Manifest.Components["api"]
	current := filepath.Join(e.Work, "effective-new")
	previous := filepath.Join(e.Work, "effective-old")
	for dir, data := range map[string]string{
		current:  `{"services":{"api":{"image":"api:new"},"db":{"image":"db:new"}}}`,
		previous: `{"services":{"api":{"image":"api:held"}}}`,
	} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, component.Group+".json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := Plan{Components: []Planned{{Name: "api"}}, Services: map[string]ServiceVersion{"api": {Hold: true}}}
	if err := e.keepHeldConfigs(&plan, current, filepath.Base(previous), e); err != nil {
		t.Fatal(err)
	}
	cfg, err := e.readServiceModel(component, filepath.Base(current))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg.Services["api"]), "api:held") || !strings.Contains(string(cfg.Declared["api"]), "api:new") ||
		!strings.Contains(string(cfg.Services["db"]), "db:new") {
		t.Fatalf("held model %+v, declaration %s", cfg.Services, cfg.Declared["api"])
	}
	plan.Services["api"] = ServiceVersion{Hold: true, DebugPort: 5006}
	if err := e.keepHeldConfigs(&plan, current, "", e); err != nil {
		t.Fatal(err)
	}
	cfg, err = e.readServiceModel(component, filepath.Base(current))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg.Services["api"]), jdwpOption) || !strings.Contains(string(cfg.Services["api"]), "5006") ||
		!strings.Contains(string(cfg.Declared["api"]), "api:new") {
		t.Fatalf("debug override %s, original %s", cfg.Services["api"], cfg.Declared["api"])
	}
	if err := e.keepHeldConfigs(&plan, current, "effective-missing", e); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing applied model returned %v", err)
	}
}

func TestDevelopFollowReleasesHeldConfigAndBuildsMirrorRevision(t *testing.T) {
	e := fixture(t)
	e.Work, e.Bridge = t.TempDir(), t.TempDir()
	const current = "effective-current"
	const image = "fixture/api"
	const oldImage = "sha256:old"
	const newImage = "sha256:new"
	commit := strings.Repeat("b", 40)
	component := e.Manifest.Components["api"]
	component.Repo, component.Image, component.Build = "app", image, &Build{Command: []string{"fixture-build"}}
	e.Manifest.Components["api"] = component
	e.Manifest.Repositories = map[string]Repository{"app": {Branch: "main"}}
	input, err := hashInputs(e.Source, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.Work, current)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	model := `{"services":{"api":{"image":"fixture/api","environment":{"SOURCE":"working"}}},"x-gitsi-declared-services":{"api":{"image":"fixture/api","environment":{"SOURCE":"declared"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "sample.json"), []byte(model), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest, Inputs: map[string]string{"api": input}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildSourcesFile), baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	item := Planned{Name: "api", Kind: "service", Repo: "app", Compose: "sample/api", Image: image, Action: "build image and start"}
	state := State{
		Source: e.Source, effective: current,
		Applied: &Plan{Project: e.Manifest.Project, Environment: e.Env, Components: []Planned{item},
			Services: map[string]ServiceVersion{"api": {Commit: "working", Hold: true}}},
	}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	built, started := false, false
	e.Run = func(_ context.Context, _ string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[0] == "fixture-build":
			if env["GITSI_DEVSTACK_COMMIT"] != commit || env["GITSI_DEVSTACK_BRANCH"] != "main" {
				t.Fatal("build did not use the pinned mirror branch and revision")
			}
			built = true
		case args[0] == "git":
			if slices.Contains(args, "rev-parse") {
				return []byte(commit + "\n"), nil
			}
			if !slices.Contains(args, "reset") && !slices.Contains(args, "clean") {
				t.Fatalf("unexpected Git command %v", args)
			}
		case args[1] == "ps":
			return []byte("container\n"), nil
		case args[1] == "inspect":
			return []byte("api " + image + " " + oldImage + " container\n"), nil
		case args[1] == "image" && args[2] == "inspect":
			if built {
				return []byte(newImage), nil
			}
			return []byte(oldImage), nil
		case args[1] == "image" && (args[2] == "tag" || args[2] == "rm"):
		case args[1] == "compose" && slices.Contains(args, "ps"): // healthy
		case args[1] == "compose" && slices.Contains(args, "up"):
			if !built {
				t.Fatal("service started before the mirror build")
			}
			data, err := os.ReadFile(args[slices.Index(args, "-f")+1])
			if err != nil || !strings.Contains(string(data), `"SOURCE":"declared"`) || strings.Contains(string(data), declaredServices) {
				t.Fatalf("Compose did not receive the released service model: %s, %v", data, err)
			}
			started = true
		default:
			t.Fatalf("unexpected command %v", args)
		}
		return nil, nil
	}
	result, err := e.Develop(t.Context(), Development{Action: "follow", Service: "api", Repository: "app"})
	if err != nil || !built || !started {
		t.Fatalf("follow returned %v, built=%v started=%v", err, built, started)
	}
	version := result.Applied.Services["api"]
	if result.InProgress || version.Hold || version.Commit != commit || version.Branch != "main" {
		t.Fatalf("follow left version %+v, in progress %v", version, result.InProgress)
	}
}

// A service deployed from an edge whose image another component shares gets a tag of its own: the other one keeps its image, so an up
// that follows is not refused.
func TestDeployLeavesTheSharedImageToTheOthers(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	const current, image = "effective-current", "fixture/api"
	component := e.Manifest.Components["api"]
	component.Repo, component.Image, component.Build = "app", image, &Build{Command: []string{"fixture-build"}}
	e.Manifest.Components["api"] = component
	e.Manifest.Repositories = map[string]Repository{"app": {Branch: "main"}}
	input, err := hashInputs(e.Source, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.Work, current, "sample.json"), `{"services":{"api":{"image":"fixture/api"}}}`)
	baseline, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest, Inputs: map[string]string{"api": input}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.Work, current, buildSourcesFile), string(baseline))
	item := Planned{Name: "api", Kind: "service", Repo: "app", Compose: "sample/api", Image: image, Action: "build image and start"}
	twin := Planned{Name: "worker", Kind: "service", Compose: "sample/worker", Image: image}
	state := State{Source: e.Source, effective: current,
		Applied: &Plan{Project: e.Manifest.Project, Environment: e.Env, Components: []Planned{item, twin}}}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	writeFile(t, filepath.Join(tree, "a.txt"), "a")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=a", "-c", "user.email=a@b", "commit", "-qm", "a"}} {
		if _, err := Exec(t.Context(), tree, nil, nil, append([]string{"git"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	tags := map[string]string{image: "sha256:old"}
	started, builds, cut := "", 0, false
	real := Exec
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[0] == "fixture-build":
			builds++
			if tags[image] = "sha256:new"; cut {
				tags[image] = "sha256:cut"
				return nil, context.Canceled
			}
		case args[0] == "git":
			return real(ctx, dir, env, in, args...)
		case args[1] == "ps":
			return []byte("c1\n"), nil
		case args[1] == "inspect":
			return []byte("api " + image + " sha256:old c1\nworker " + image + " sha256:old c2\n"), nil
		case args[1] == "image" && args[2] == "tag":
			id := args[3]
			if tags[id] != "" {
				id = tags[id]
			}
			tags[args[4]] = id
		case args[1] == "image" && args[2] == "inspect":
			return []byte(tags[args[len(args)-1]]), nil
		case args[1] == "compose" && slices.Contains(args, "up"):
			data, err := os.ReadFile(args[slices.Index(args, "-f")+1])
			if err != nil {
				return nil, err
			}
			var cfg struct {
				Services map[string]struct{ Image string }
			}
			if err := json.Unmarshal(data, &cfg); err != nil {
				return nil, err
			}
			started = tags[cfg.Services["api"].Image]
		}
		return nil, nil
	}
	got, err := e.Develop(t.Context(), Development{Action: "deploy", Service: "api", Repository: "app", Worktree: tree})
	if err != nil {
		t.Fatal(err)
	}
	if started != "sha256:new" || tags[image] != "sha256:old" {
		t.Fatalf("runs %q, tags %v", started, tags)
	}
	if _, err := e.Develop(t.Context(), Development{Action: "deploy", Service: "api", Repository: "app", Worktree: tree}); err != nil || builds != 1 {
		t.Fatalf("the same code was built %d times: %v", builds, err)
	}
	cut = true
	writeFile(t, filepath.Join(tree, "a.txt"), "edited")
	if _, err := e.Develop(t.Context(), Development{Action: "deploy", Service: "api", Repository: "app", Worktree: tree}); err == nil || builds != 2 || tags[image] != "sha256:old" {
		t.Fatalf("a build cut short left %v after %d builds: %v", tags, builds, err)
	}
	held := &transition{Images: map[string]runningImage{e.identity(item): {ID: "sha256:new", Reference: e.heldImage(got.Applied, item, nil)}}}
	tags[image] = "sha256:rebuilt" // for the other component
	if err := e.validateHeldImages(t.Context(), *got.Applied, held); err != nil {
		t.Fatal(err)
	}
}
