package provision

import (
	"bytes"
	"compress/gzip"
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

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"time"
)

// fakeDocker is the Docker of each machine, by its home. An image is its content; each engine gives it an ID of its own.
type fakeDocker struct {
	off     map[string]bool
	remote  map[string]bool              // the hub's context is selected
	images  map[string]map[string]string // home -> name -> content
	running map[string]map[string]string // home -> container -> image
	sent    []string                     // images that travelled
	ups     []string                     // "<home> <command>" gitsi ran
}

func imageIDOf(home, content string) string {
	return fmt.Sprintf("sha256:%x", filepath.Base(home)+content)
}

func (d *fakeDocker) run(_ context.Context, in io.Reader, out io.Writer, args ...string) error {
	home := os.Getenv("HOME")
	if args[0] == "context" {
		name := "default"
		if d.remote[home] {
			name = dockercli.ContextName
		}
		fmt.Fprintln(out, name)
		return nil
	}
	if d.off[home] {
		return errors.New("docker: the engine does not run")
	}
	images := d.images[home]
	switch args[0] {
	case "info":
		fmt.Fprintln(out, 8<<30)
	case "ps":
		for name, image := range d.running[home] {
			fmt.Fprintf(out, "%s\t%s\t%s\n", name, filepath.Join(devstack.Root(layout.ForHub(config.Default(), home).Home), "shop", "source", "one"), image)
		}
		fmt.Fprintln(out, "mine\t\tpostgres:18")
		fmt.Fprintf(out, "other\t%s\tredis:7\n", filepath.Join(home, "work"))
	case "image":
		content, ok := images[args[len(args)-1]]
		if !ok {
			return errors.New("docker image: exit status 1: Error response from daemon: No such image: " + args[len(args)-1])
		}
		fmt.Fprintf(out, "%s %q\n", imageIDOf(home, content), content)
	case "save":
		some := map[string]string{}
		for _, name := range args[1:] {
			some[name] = images[name]
			d.sent = append(d.sent, name)
		}
		return json.NewEncoder(out).Encode(some)
	case "load":
		b, err := io.ReadAll(in)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, &images)
	case "stop":
		for _, name := range args[1:] {
			delete(d.running[home], name)
		}
	default:
		return fmt.Errorf("unexpected docker %v", args)
	}
	return nil
}

// stack leaves the project shop deployed on the laptop, whose Docker has two images that the pc lacks and one that it has.
func (h *hereTest) stack(kinds ...string) *fakeDocker {
	h.Helper()
	d := &fakeDocker{off: map[string]bool{}, images: map[string]map[string]string{}, running: map[string]map[string]string{}}
	home := h.laptop.home
	d.images[home] = map[string]string{"shop/api:local": "api one", "gateway:1": "gateway", "redis:7": "redis"}
	d.images[h.pc.home] = map[string]string{"redis:7": "redis", "shop/api:local": "api zero"}
	d.running[home] = map[string]string{"shop-api": "shop/api:local", "shop-gateway": "gateway:1", "shop-redis": "redis:7", "shop-old": "0123456789ab"}
	runDocker = d.run
	runSelf = func(_ context.Context, _ *module.Env, args []string) error {
		here := os.Getenv("HOME")
		d.ups = append(d.ups, filepath.Base(here)+" "+strings.Join(args, " "))
		d.running[here] = map[string]string{"shop-api": "shop/api:local"}
		h.deployed(here, d)
		return nil
	}
	h.deployed(home, d, kinds...)
	h.docker = d
	return d
}

func (h *hereTest) deployed(home string, d *fakeDocker, kinds ...string) {
	h.Helper()
	components := []map[string]string{{"name": "app", "kind": "service"}}
	for _, kind := range kinds {
		components = append(components, map[string]string{"name": "db", "kind": kind})
	}
	b, err := json.Marshal(map[string]any{
		"applied":     map[string]any{"project": "shop", "environment": "dev", "requested": []string{"app"}, "components": components},
		"builds":      map[string]string{"app": "key1:" + imageIDOf(home, d.images[home]["shop/api:local"]), "gone": "key2:sha256:ffff"},
		"build_parts": map[string]any{"app": map[string]string{"recipe": "r"}},
	})
	if err != nil {
		h.Fatal(err)
	}
	h.write(filepath.Join(home, ".gitsi", "devstack", "shop", "state.json"), string(b))
}

func TestMoveHereTakesTheStackAlongAndBack(t *testing.T) {
	h := newHereTest(t)
	d := h.stack()
	want := h.develop(h.laptop)
	if err := h.pc.moveHere("-dry-run"); err != nil || len(d.sent) != 0 || len(d.running[h.laptop.home]) != 4 ||
		!strings.Contains(h.pc.out.String(), "shop (dev) stops there and starts here") || !strings.Contains(h.pc.out.String(), "2 Docker images to copy") {
		t.Fatalf("%v %v\n%s", err, d.sent, h.pc.out)
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, h.pc.out, h.laptop.out)
	}
	h.isHub(h.pc, 1, want)
	if !slices.Equal(d.sent, []string{"gateway:1", "shop/api:local"}) || d.images[h.pc.home]["shop/api:local"] != "api one" {
		t.Errorf("sent %v, there %v", d.sent, d.images[h.pc.home])
	}
	if len(d.running[h.laptop.home]) != 0 || !slices.Equal(d.ups, []string{filepath.Base(h.pc.home) + " devstack up --project shop --env dev --service app"}) {
		t.Errorf("running %v, started %v", d.running, d.ups)
	}

	h.greet(h.laptop)
	if err := h.laptop.moveHere(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, h.laptop.out, h.pc.out)
	}
	h.isHub(h.laptop, 2, want)
	if len(d.sent) != 2 || len(d.ups) != 2 || len(d.running[h.pc.home]) != 0 {
		t.Errorf("going back sent %v, started %v, left %v", d.sent, d.ups, d.running[h.pc.home])
	}
}

// The record of a build travels with its image, under the ID that the other Docker gives it, so that it is not built again.
func TestMoveHereTakesTheRecordOfTheBuilds(t *testing.T) {
	h := newHereTest(t)
	d := h.stack()
	runSelf = func(context.Context, *module.Env, []string) error { return errors.New("exit status 1") }
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("a stack that does not start is not an error of the move: %v", err)
	}
	if !strings.Contains(h.pc.out.String(), "shop did not start") {
		t.Errorf("%s", h.pc.out)
	}
	builds, err := devstack.BuildRecords(filepath.Join(h.pc.home, ".gitsi", "devstack", "shop"))
	if b := builds["app"]; err != nil || len(builds) != 1 || b.Key != "key1" || b.Image != imageIDOf(h.pc.home, d.images[h.laptop.home]["shop/api:local"]) || b.Parts["recipe"] != "r" {
		t.Errorf("%+v %v; sent %v, there %v", builds, err, d.sent, d.images[h.pc.home])
	}
}

func TestMoveHereLeavesAStackOfAnEdgeToThatEdge(t *testing.T) {
	h := newHereTest(t)
	d := h.stack("remote")
	if err := h.pc.moveHere(); err != nil {
		t.Fatal(err)
	}
	if len(d.ups) != 0 || !strings.Contains(h.pc.out.String(), "Start it on that edge:\n    gitsi devstack up --project shop --env dev --service app") {
		t.Errorf("%v\n%s", d.ups, h.pc.out)
	}
}

func TestLoadImagesOnlyOnAReserveAndOnlyWhole(t *testing.T) {
	h := newHereTest(t)
	h.stack()
	var wire bytes.Buffer
	z := gzip.NewWriter(proto.NewArmorWriter(&wire))
	_, _ = io.WriteString(z, `{"new:1":"new"}`)
	_ = z.Close()
	load := func(m *herePC, data []byte) (err error) {
		m.as(func() {
			env := *m.env
			env.Stdin = bytes.NewReader(data)
			err = loadImages(t.Context(), &env, nil)
		})
		return err
	}
	if err := load(h.laptop, wire.Bytes()); err == nil {
		t.Error("the hub took images")
	}
	lines := bytes.SplitAfter(wire.Bytes(), []byte("\n"))
	if err := load(h.pc, bytes.Join(lines[:len(lines)-2], nil)); err == nil {
		t.Error("a stream that was cut was taken")
	}
	if err := load(h.pc, wire.Bytes()); err != nil || h.docker.images[h.pc.home]["new:1"] != "new" {
		t.Errorf("%v %v", err, h.docker.images[h.pc.home])
	}
	h.pc.as(func() {
		_ = h.pc.env.Config.Update(func(c *config.Config) error { c.Reserve = config.Reserve{}; return nil })
	})
	if err := load(h.pc, wire.Bytes()); err == nil {
		t.Error("an edge that is not a reserve took images")
	}
}

func TestMovableImagesLeavesOutWhatHasNoName(t *testing.T) {
	list := []stackContainer{{image: "localhost:5000/a/b:1"}, {image: "redis"}, {image: "redis"}, {image: "sha256:" + strings.Repeat("a", 64)}, {image: "0123456789ab"}, {image: "redis@sha256:" + strings.Repeat("a", 64)}, {image: "--all"}}
	if got := movableImages(list); !slices.Equal(got, []string{"localhost:5000/a/b:1", "redis"}) {
		t.Error(got)
	}
}

// A docker that hangs ends the move, which holds the lock of every copy.
func TestMoveHereDoesNotWaitForeverForTheFirstCopy(t *testing.T) {
	h := newHereTest(t)
	d, limit := h.stack(), copyLimit
	t.Cleanup(func() { copyLimit = limit })
	copyLimit = 2 * time.Second
	runDocker = func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
		if args[0] != "save" {
			return d.run(ctx, in, out, args...)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("nobody stopped it")
		}
	}
	if err := h.pc.moveHere(); err == nil || !strings.Contains(err.Error(), "took more than 2s") {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	if h.laptop.reload(); h.laptop.env.Config.Role != config.RoleHub || !h.laptop.sys.running {
		t.Error("the hub does not go on")
	}
}

// The commits the hub deployed go with each copy, so that the stack starts with them and not with older ones of this machine.
func TestTheCopyTakesTheDeployedCommits(t *testing.T) {
	h := newHereTest(t)
	state := func(m *herePC, folder string) string {
		return filepath.Join(m.home, ".gitsi", folder, "shop", "state.json")
	}
	deploy := func(commit string) {
		h.write(state(h.laptop, "devstack"), `{"applied":{"project":"shop","environment":"dev","components":[{"name":"app","kind":"service","repository":"api","branch":"main"}],"revisions":{"api":"`+commit+`"}}}`)
	}
	theirs := func() devstack.State {
		s, err := devstack.Engine{Work: filepath.Dir(state(h.pc, "devstack"+reserveSuffix))}.Status()
		if err != nil || s.BroughtPlan == nil {
			t.Fatalf("%+v %v", s, err)
		}
		return s
	}
	deploy("one")
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if s := theirs(); s.BroughtPlan.Revisions["api"] != "one" || s.BroughtPlan.Environment != "dev" || s.BroughtPlan.Components[0].Branch != "main" || s.Applied != nil {
		t.Errorf("%+v", s.BroughtPlan)
	}
	// it was the hub for a while, with an older commit
	h.write(state(h.pc, "devstack"+reserveSuffix), `{"applied":{"environment":"dev","revisions":{"api":"zero"}},"brought_plan":{"environment":"dev","revisions":{"api":"one"}},"brought_tried":true}`)
	deploy("two")
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if s := theirs(); s.BroughtPlan.Revisions["api"] != "two" || s.BroughtTried || s.Applied.Revisions["api"] != "zero" {
		t.Errorf("%+v tried %v", s.BroughtPlan, s.BroughtTried)
	}
}

func TestStartingAStackSaysWhatDoesNotComeAlong(t *testing.T) {
	work := filepath.Join(t.TempDir(), "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(`{"applied":{"environment":"dev","components":[{"name":"app","kind":"service"},{"name":"web","kind":"service"}],"service_versions":{"app":{"commit":"x","hold":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _, err := devstack.Deployed(work)
	if err != nil {
		t.Fatal(err)
	}
	old := runSelf
	t.Cleanup(func() { runSelf = old })
	runSelf = func(context.Context, *module.Env, []string) error { return nil }
	var out bytes.Buffer
	startStacks(t.Context(), &module.Env{Stdout: &out}, []devstack.Stack{s})
	if !strings.Contains(out.String(), "app ran a version of its own") {
		t.Errorf("%s", out.String())
	}
}
