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
				env, _ := json.Marshal(c["env"])
				fmt.Fprintf(&out, "%s %q {\"Status\":%q,\"Health\":{\"Status\":%q},\"ExitCode\":143,\"FinishedAt\":\"2026-01-02T03:04:05Z\"} %s\n", labels, c["image"], c["state"], c["health"], env)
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
		"replaced by hand": {func(f *planned) { f.containers[1]["hash"] = "other" }, map[string]string{"api": "recreate its container was not created"}},
		"replaced by hand, with another value": {func(f *planned) {
			f.containers[1]["hash"], f.containers[1]["env"] = "other", []string{"KEY=x", "SAME=1"}
		},
			map[string]string{"api": "recreate its container was not created from the applied configuration; variables KEY"}},
		"from before the applied selection": {func(f *planned) {
			f.containers[1]["hash"], f.s.Applied.Components = "other", f.s.Applied.Components[:1]
			f.containers[1]["env"] = []string{"KEY=old-secret", "SAME=1"}
		}, map[string]string{"api": "recreate its container is from an earlier deployment, and is not part of the applied selection"}},
		"stopped by a signal": {func(f *planned) { f.containers[1]["state"] = "exited" }, map[string]string{"api": "start its container is exited (code 143, stopped by a signal such as docker stop, 2026-01-0"}},
		"stopped by hand":     {func(f *planned) { f.containers[1]["state"] = "exited" }, map[string]string{"api": "start its container is exited"}},
		"unhealthy":           {func(f *planned) { f.containers[0]["health"] = "unhealthy" }, map[string]string{"db": "start its container is unhealthy"}},
		"removed":             {func(f *planned) { f.containers = f.containers[:1] }, map[string]string{"api": "start it has no container"}},
		"one replica is old":  {func(f *planned) { f.containers = append(f.containers, running("api", "old", "id-api")) }, map[string]string{"api": "recreate"}},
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
	// the one that shares the image has the old one while this is compared
	f.model = strings.Replace(f.model, `"db":{"image":"db:1"}`, `"db":{"image":"api:1"}`, 1)
	f.containers[0]["image"] = "id-api"
	if got := f.changes(t)["db"]; got.Action != "recreate" || !strings.Contains(got.Reason, "built again for another") {
		t.Fatalf("shared image: %+v", got)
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
	project, work := dockerProject(t)
	revision := func(digest, readme, conf, value string) Engine {
		return dockerRevision(t, project, work, digest, readme, conf, value, "sleep 600 & wait")
	}
	roots := []string{"init", "side", "web"}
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

// dockerProject names a disposable Compose project and removes it when the test ends.
func dockerProject(t *testing.T) (project, work string) {
	t.Helper()
	project, work = fmt.Sprintf("gitsi-plan-%x", time.Now().UnixNano()), t.TempDir()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := Exec(ctx, work, nil, nil, "docker", "compose", "-p", project, "down", "-v", "-t", "1"); err != nil {
			t.Error(err)
		}
	})
	return project, work
}

// dockerRevision is a registered revision of a project with two services (one in a profile) and a job.
func dockerRevision(t *testing.T, project, work, digest, readme, conf, value, webRuns string) Engine {
	t.Helper()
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
    command: ["sh", "-c", "trap exit TERM; `+webRuns+`"]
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

func TestDockerUpTouchesOnlyWhatChanged(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	project, work := dockerProject(t)
	const runs = "sleep 600 & wait"
	roots := []string{"init", "side", "web"}
	ups := map[string]bool{} // the services Compose was asked to start
	ids := func() map[string]string {
		t.Helper()
		found := map[string]string{}
		for _, service := range []string{"web", "side"} {
			out, err := Exec(t.Context(), work, nil, nil, "docker", "ps", "-aq", "--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service="+service)
			if err != nil {
				t.Fatal(err)
			}
			found[service] = strings.TrimSpace(string(out))
		}
		return found
	}
	apply := func(e Engine) (State, error) {
		clear(ups)
		e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
			if i := slices.Index(args, "up"); i >= 0 {
				for _, service := range []string{"web", "side"} {
					if slices.Contains(args[i:], service) {
						ups[service] = true
					}
				}
			}
			return Exec(ctx, dir, env, in, args...)
		}
		return e.Apply(t.Context(), roots, false)
	}
	first := dockerRevision(t, project, work, "a", "one", "one", "x", runs)
	s, err := apply(first)
	if err != nil {
		t.Fatal(err)
	}
	job, before := s.Jobs["init"], ids()
	step := func(name string, e Engine, wantUps int, replaced ...string) {
		t.Helper()
		s, err := apply(e)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		after := ids()
		for service := range after {
			if changed := after[service] != before[service]; changed != slices.Contains(replaced, service) {
				t.Errorf("%s: %s replaced=%v", name, service, changed)
			}
		}
		if len(ups) != wantUps {
			t.Errorf("%s: compose up for %v, want %d", name, ups, wantUps)
		}
		if s.Jobs["init"] != job {
			t.Errorf("%s: the job ran again", name)
		}
		before = after
	}
	step("nothing", first, 0)
	step("a file nobody mounts", dockerRevision(t, project, work, "b", "two", "one", "x", runs), 0)
	step("a value", dockerRevision(t, project, work, "c", "two", "one", "y", runs), 1, "side")
	if _, err := Exec(t.Context(), work, nil, nil, "docker", "compose", "-p", project, "kill", "web"); err != nil {
		t.Fatal(err)
	}
	last := dockerRevision(t, project, work, "c", "two", "one", "y", runs)
	step("stopped by hand", last, 1)
	last.Force = true
	step("force", last, 2)

	// what fails is put back as it was, and the rest is not touched
	if _, err := apply(dockerRevision(t, project, work, "d", "two", "one", "y", "exit 3")); err == nil || !strings.Contains(err.Error(), "web") {
		t.Fatalf("a service that ends at once was accepted: %v", err)
	}
	if after := ids(); after["side"] != before["side"] {
		t.Error("the failure of one service replaced another")
	}
	found, err := last.containers(t.Context())
	if err != nil || !allRunning(found[project+"/web"]) || !allRunning(found[project+"/side"]) {
		t.Errorf("after the rollback: %+v, %v", found, err)
	}
}
