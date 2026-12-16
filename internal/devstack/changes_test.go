package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// planned is a deployed selection (db, api, and a job) and a fake Docker that runs it as it was applied.
type planned struct {
	e          Engine
	s          State
	plan       Plan
	model      string
	containers []map[string]any
	hashes     string
	images     string
	manifest   string // what the image's platform manifest is now
	fail       string // the Docker command that fails
}

const plannedModel = `{"services":{"db":{"image":"db:1"},
	"api":{"image":"api:1","environment":{"KEY":"old-secret","SAME":"1"},"volumes":[{"type":"volume","source":"d","target":"/data"}]},
	"init":{"image":"db:1","environment":{"TOPICS":"a"}}},"networks":{"net":{"name":"n"}}}`

func running(service, hash, image string) map[string]any {
	return map[string]any{"service": service, "hash": hash, "image": image, "state": "running", "health": "healthy"}
}

func newPlanned(t *testing.T) *planned {
	t.Helper()
	f := &planned{e: fixture(t), model: plannedModel, hashes: "db h-db\napi h-api\ninit h-init\n", images: "db:1 id-db\napi:1 id-api\n"}
	f.e.Manifest.Components = map[string]Component{"db": {Group: "sample", Service: "db"}, "api": {Group: "sample", Service: "api"}, "init": {Group: "sample", Service: "init"}}
	f.containers = []map[string]any{running("db", "h-db", "id-db"), running("api", "h-api", "id-api")}
	f.plan = Plan{Environment: "local", Components: []Planned{{Name: "db", Kind: "infra", Compose: "sample/db"},
		{Name: "init", Kind: "job", Compose: "sample/init"}, {Name: "api", Kind: "service", Compose: "sample/api"}, {Name: "far", Kind: "remote"}}}
	applied := f.plan
	f.s = State{Applied: &applied, effective: saveModel(t, f.e, "effective-a", plannedModel), Builds: map[string]string{}, Jobs: map[string]string{}}
	model, err := parseSnapshot([]byte(plannedModel))
	if err != nil {
		t.Fatal(err)
	}
	service, _ := model.service("init")
	f.s.Jobs["init"] = f.e.jobKey(service, f.plan.Components[1], &f.s)
	f.e.Run = func(_ context.Context, _ string, _ map[string]string, in io.Reader, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		if f.fail != "" && strings.Contains(call, f.fail) {
			return nil, errors.New("docker failed")
		}
		switch {
		case strings.Contains(call, " ps "):
			return []byte(strings.Repeat("id\n", len(f.containers))), nil
		case strings.Contains(call, "--hash"):
			if !strings.Contains(call, "-f - --profile *") || in == nil {
				t.Errorf("the model must go through standard input, with every profile: %s", call)
			}
			return []byte(f.hashes), nil
		case strings.Contains(call, "image ls"):
			return []byte(f.images), nil
		case strings.Contains(call, "--platform"):
			return []byte(f.manifest), nil
		case strings.Contains(call, " version "):
			return []byte("linux/amd64"), nil
		case strings.Contains(call, "image inspect"):
			return nil, errors.New("no such image")
		case strings.Contains(call, " inspect "):
			var out bytes.Buffer
			for _, c := range f.containers {
				oneoff := fmt.Sprint(c["oneoff"] == true)
				labels, _ := json.Marshal(map[string]any{"com.docker.compose.project": "example-sample", "com.docker.compose.service": c["service"],
					"com.docker.compose.config-hash": c["hash"], "com.docker.compose.image": "m-" + fmt.Sprint(c["image"]), "com.docker.compose.oneoff": oneoff})
				fmt.Fprintf(&out, "%s %q {\"Status\":%q,\"Health\":{\"Status\":%q}}\n", labels, c["image"], c["state"], c["health"])
			}
			return out.Bytes(), nil
		}
		t.Errorf("unexpected command: %s", call)
		return nil, nil
	}
	return f
}

func (f *planned) changes(t *testing.T) map[string]Change {
	t.Helper()
	f.plan.effectiveGroups = map[string]effectiveGroup{"sample": f.e.readEffectiveGroup([]byte(f.model))}
	if err := f.e.PlanChanges(t.Context(), &f.plan, f.s); err != nil {
		t.Fatal(err)
	}
	found := map[string]Change{}
	for _, c := range f.plan.Changes {
		found[c.Component] = c
	}
	return found
}

func TestPlanSaysWhatAnUpWouldTouch(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*planned)
		want map[string]string // component: action, and a piece of the reason
	}{
		"nothing": {func(*planned) {}, nil},
		"a value": {func(f *planned) {
			f.model = strings.Replace(f.model, "old-secret", "new-secret", 1)
			f.hashes = strings.Replace(f.hashes, "h-api", "h-new", 1)
		}, map[string]string{"api": "recreate variables KEY"}},
		"a mount and the image's name": {func(f *planned) {
			f.model = strings.NewReplacer(`"source":"d"`, `"source":"e"`, `"api:1"`, `"api:2"`).Replace(f.model)
			f.hashes = strings.Replace(f.hashes, "h-api", "h-new", 1)
		}, map[string]string{"api": "recreate image; mounts /data"}},
		"replaced by hand":   {func(f *planned) { f.containers[1]["hash"] = "other" }, map[string]string{"api": "recreate its container was not created"}},
		"stopped by hand":    {func(f *planned) { f.containers[1]["state"] = "exited" }, map[string]string{"api": "start its container is exited"}},
		"unhealthy":          {func(f *planned) { f.containers[0]["health"] = "unhealthy" }, map[string]string{"db": "start its container is unhealthy"}},
		"removed":            {func(f *planned) { f.containers = f.containers[:1] }, map[string]string{"api": "start it has no container"}},
		"one replica is old": {func(f *planned) { f.containers = append(f.containers, running("api", "old", "id-api")) }, map[string]string{"api": "recreate"}},
		"a leftover of compose": {func(f *planned) {
			c := running("api", "old", "x")
			c["oneoff"] = true
			f.containers = append(f.containers, c)
		}, nil},
		"another image":           {func(f *planned) { f.images = "db:1 id-db\napi:1 id-new\n"; f.manifest = "m-new" }, map[string]string{"api": "recreate its image changed"}},
		"the same image, rebuilt": {func(f *planned) { f.images = "db:1 id-db\napi:1 id-new\n"; f.manifest = "m-id-api" }, nil},
		"the image is gone":       {func(f *planned) { f.images = "db:1 id-db\n" }, map[string]string{"api": "recreate its image changed"}},
		"compose says nothing":    {func(f *planned) { f.hashes = "db h-db\n" }, map[string]string{"api": "recreate Compose could not compare it"}},
		"compose fails":           {func(f *planned) { f.fail = "--hash" }, map[string]string{"api": "recreate Compose could not", "db": "recreate Compose could not"}},
		"a network": {func(f *planned) { f.model = strings.Replace(f.model, `"name":"n"`, `"name":"m"`, 1) },
			map[string]string{"api": "recreate a network", "db": "recreate a network"}},
		"a job's value": {func(f *planned) { f.model = strings.Replace(f.model, `"TOPICS":"a"`, `"TOPICS":"a,b"`, 1) },
			map[string]string{"init": "run variables TOPICS"}},
		"a job never run": {func(f *planned) { f.s.Jobs = nil }, map[string]string{"init": "run it has not run"}},
		"held by debug": {func(f *planned) {
			f.plan.Services = map[string]ServiceVersion{"api": {Hold: true}}
			f.containers[1]["hash"] = "debug"
		}, map[string]string{"api": "keep"}},
		"held and stopped": {func(f *planned) {
			f.plan.Services = map[string]ServiceVersion{"api": {Hold: true}}
			f.containers[1]["state"] = "exited"
		}, map[string]string{"api": "start its container is exited"}},
		"out of the selection": {func(f *planned) {
			f.plan.Components = slices.DeleteFunc(slices.Clone(f.plan.Components), func(p Planned) bool { return p.Name == "api" })
		}, map[string]string{"api": "stop no longer"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPlanned(t)
			c.edit(f)
			got := f.changes(t)
			for component, change := range got {
				if text := change.Action + " " + change.Reason; c.want[component] == "" && change.Action != "none" || !strings.HasPrefix(text, c.want[component]) {
					t.Errorf("%s: %q, want %q", component, text, c.want[component])
				}
			}
			for component := range c.want {
				if _, ok := got[component]; !ok {
					t.Errorf("%s is missing: %v", component, got)
				}
			}
			if raw, _ := json.Marshal(f.plan); bytes.Contains(raw, []byte("-secret")) {
				t.Error("the plan shows a value")
			}
		})
	}
}

func TestPlanBuildsWhatGotANewCommit(t *testing.T) {
	f := newPlanned(t)
	api := f.e.Manifest.Components["api"]
	api.Repo, api.Image, api.Build = "shop", "api:1", &Build{Command: []string{"make-image"}}
	f.e.Manifest.Components["api"] = api
	f.e.Manifest.Repositories = map[string]Repository{"shop": {Branch: "main"}}
	f.plan.Components[2].Action, f.plan.Components[2].Repo = "build image and start", "shop"
	f.plan.Revisions = map[string]string{"shop": strings.Repeat("a", 40)}
	job, err := f.e.newBuildJob(f.plan, f.plan.Components[2], map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	f.s.Builds["api"], f.s.BuildParts = job.key+":id-api", map[string]map[string]string{"api": job.parts}
	if got := f.changes(t)["api"]; got.Action != "none" {
		t.Fatalf("same commit: %+v", got)
	}
	f.plan.Revisions["shop"] = strings.Repeat("b", 40)
	if got := f.changes(t)["api"]; got.Action != "build" || got.Reason != "build inputs changed: revision" {
		t.Fatalf("new commit: %+v", got)
	}
}

func TestPlanWithoutDockerOrWithErrorsShowsNoChanges(t *testing.T) {
	for _, command := range []string{" ps ", " inspect ", "image ls"} {
		f := newPlanned(t)
		f.fail = command
		f.plan.effectiveGroups = map[string]effectiveGroup{"sample": f.e.readEffectiveGroup([]byte(f.model))}
		if err := f.e.PlanChanges(t.Context(), &f.plan, f.s); err == nil || f.plan.Changes != nil {
			t.Errorf("%s: %v, %v", command, err, f.plan.Changes)
		}
	}
	f := newPlanned(t)
	f.plan.Errors = []string{"api: a value is missing"}
	if err := f.e.PlanChanges(t.Context(), &f.plan, f.s); err != nil || f.plan.Changes != nil {
		t.Errorf("a plan that cannot run: %v, %v", err, f.plan.Changes)
	}
}

// The hash gitsi asks for is the one Compose records, for a project whose files moved to another revision's folder.
func TestDockerPlanMatchesWhatComposeDeployed(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	project := fmt.Sprintf("gitsi-plan-%x", time.Now().UnixNano())
	work := t.TempDir()
	revision := func(digest, readme, conf, value string) Engine {
		e := Engine{Work: work, Run: Exec, Env: "dev", Source: filepath.Join(work, "registry", "snapshots", strings.Repeat(digest, 64))}
		e.Manifest = Manifest{Project: project, Mode: "hub", Compose: map[string]Group{"stack": {Name: project, Files: []string{"compose.yml"}}},
			Environments: map[string]Environment{"dev": {}},
			Components: map[string]Component{"web": {Group: "stack", Service: "web"}, "side": {Group: "stack", Service: "side"},
				"init": {Group: "stack", Service: "init", Kind: "job"}}}
		writeFile(t, filepath.Join(e.Source, "README.md"), readme)
		writeFile(t, filepath.Join(e.Source, "devstack.yml"), `x-devstack:
  version: 1
  project: `+project+`
  mode: hub
  compose:
    stack: {name: `+project+`, files: [compose.yml]}
  environments:
    dev: {}
  components:
    web: {group: stack, service: web}
    side: {group: stack, service: side}
    init: {group: stack, service: init, kind: job}
`)
		writeFile(t, filepath.Join(e.Source, "web.conf"), conf)
		writeFile(t, filepath.Join(e.Source, "compose.yml"), `services:
  web:
    image: busybox:1.37
    command: ["sh", "-c", "trap exit TERM; sleep 600 & wait"]
    volumes: ["./web.conf:/web.conf:ro"]
  side:
    image: busybox:1.37
    profiles: [extra]
    command: ["sh", "-c", "trap exit TERM; sleep 600 & wait"]
    environment: {VALUE: '`+value+`'}
  init:
    image: busybox:1.37
    command: ["cat", "/web.conf"]
    volumes: ["./web.conf:/web.conf:ro"]
`)
		return e
	}
	roots := []string{"init", "side", "web"}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := Exec(ctx, work, nil, nil, "docker", "compose", "-p", project, "down", "-v", "-t", "1"); err != nil {
			t.Error(err)
		}
	})
	expect := func(name string, e Engine, want string) {
		t.Helper()
		s, err := e.Status()
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.Preview(t.Context(), roots, s)
		if err == nil {
			err = e.PlanChanges(t.Context(), &p, s)
		}
		if err != nil || len(p.Errors) > 0 {
			t.Fatalf("%s: %v %v", name, err, p.Errors)
		}
		var got []string
		for _, c := range p.Changes {
			if c.Action != "none" {
				got = append(got, c.Component+" "+c.Action+" "+c.Reason)
			}
		}
		slices.Sort(got)
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", name, strings.Join(got, ", "), want)
		}
	}
	one := revision("a", "one", "one", "with-$$literal")
	if _, err := one.Apply(t.Context(), roots, false); err != nil {
		t.Fatal(err)
	}
	expect("applied", one, "")
	expect("a file nobody mounts", revision("b", "two", "one", "with-$$literal"), "")
	expect("a mounted file", revision("c", "one", "two", "with-$$literal"), "init run mounts /web.conf, web recreate mounts /web.conf")
	expect("a value", revision("d", "one", "one", "other"), "side recreate variables VALUE")
	if _, err := Exec(t.Context(), work, nil, nil, "docker", "compose", "-p", project, "kill", "web"); err != nil {
		t.Fatal(err)
	}
	expect("stopped by hand", one, "web start its container is exited")
	if _, err := revision("b", "two", "one", "with-$$literal").Apply(t.Context(), roots, false); err != nil {
		t.Fatal(err)
	}
	expect("applied again", one, "")
}
