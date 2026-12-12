package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type stackLab struct {
	dir, project, binary string
	env                  []string
}

func newStackLab(t *testing.T) stackLab {
	t.Helper()
	binary := os.Getenv("GITSI_LAB_DEVSTACK_BINARY")
	if binary == "" {
		t.Skip("requires an explicit binary and Docker Compose")
	}
	home := t.TempDir()
	s := stackLab{dir: filepath.Join(home, "source"), project: "lab" + strings.ToLower(rand.Text()), binary: binary}
	s.env = append(os.Environ(),
		"HOME="+home, "USERPROFILE="+home, "LOCALAPPDATA="+home, "XDG_CACHE_HOME="+home,
		"GITSI_DEVSTACK_HOME="+filepath.Join(home, "work"),
		"LAB_FIRST=", "LAB_SECOND=", "DOCKER_CONTEXT=default")
	if counters := os.Getenv("GITSI_LAB_COUNTERS"); counters != "" {
		s.env = append(s.env, "GOCOVERDIR="+counters)
	}
	for _, name := range []string{"devstack.yml", "compose.yml"} {
		data, err := os.ReadFile(filepath.Join("testdata", "devstack", name))
		if err != nil {
			t.Fatal(err)
		}
		s.write(t, name, strings.ReplaceAll(string(data), "LAB_PROJECT", s.project))
	}
	s.write(t, "devstack.d/batch.yml", "x-devstack:\n  selections: {batch: [worker]}\n")
	t.Cleanup(func() { s.compose(t, "down", "--volumes", "--remove-orphans") })
	return s
}

func (s stackLab) write(t *testing.T, name, data string) {
	t.Helper()
	path := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func (s stackLab) compose(t *testing.T, args ...string) string {
	t.Helper()
	// Cleanup must still run after the test context has been canceled.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--context", "default", "compose", "-p", s.project, "-f", "compose.yml"}, args...)...)
	cmd.Dir, cmd.Env = s.dir, s.env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("compose %v: %v", args, err)
	}
	return string(out)
}

const privateMarker = "lab-private-canary"

func (s stackLab) run(t *testing.T, code int, dst any, args ...string) {
	t.Helper()
	args = append(args, "--manifest", filepath.Join(s.dir, "devstack.yml"))
	cmd := exec.CommandContext(t.Context(), s.binary, append([]string{"--json", "devstack"}, args...)...)
	cmd.Dir, cmd.Env = s.dir, s.env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if bytes.Contains(out, []byte(privateMarker)) || strings.Contains(stderr.String(), privateMarker) {
		t.Fatalf("%v exposed private data", args)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		t.Fatalf("%v expected exit %d, got %v: %.500s", args, code, err, stderr.String())
	}
	if dst != nil {
		if err := json.Unmarshal(out, dst); err != nil || !strings.HasPrefix(strings.TrimSpace(string(out)), "{") {
			t.Fatalf("%v expected JSON object: %v", args, err)
		}
	}
}

type stackPlan struct {
	Project, Environment string
	Requested            []string
	Components           []struct{ Name string }
}

func assertNames(t *testing.T, field string, got []string, want string) {
	t.Helper()
	expected := strings.Fields(want)
	slices.Sort(expected)
	if !slices.Equal(slices.Sorted(slices.Values(got)), expected) {
		t.Fatalf("%s: got %v, want %v", field, got, expected)
	}
}

func (s stackLab) checkPlan(t *testing.T, p stackPlan, roots, services string) {
	t.Helper()
	if p.Project != s.project || p.Environment != "local" {
		t.Fatalf("unexpected project/environment %s/%s", p.Project, p.Environment)
	}
	assertNames(t, "requested", p.Requested, roots)
	var names []string
	for _, c := range p.Components {
		names = append(names, c.Name)
	}
	assertNames(t, "components", names, services)
}

func (s stackLab) checkState(t *testing.T, roots, services string) {
	t.Helper()
	var status struct{ Applied *stackPlan }
	s.run(t, 0, &status, "status")
	if roots == "" {
		if status.Applied != nil {
			t.Fatal("unexpected applied plan")
		}
	} else {
		if status.Applied == nil {
			t.Fatal("missing applied plan")
		}
		s.checkPlan(t, *status.Applied, roots, services)
	}
	assertNames(t, "running", strings.Fields(s.compose(t, "ps", "--status", "running", "--services")), services)
}

func TestDevstackPlanning(t *testing.T) {
	s := newStackLab(t)
	for _, tc := range []struct{ name, input, roots, services string }{
		{"default follows Compose dependencies", "", "api", "api db"},
		{"fragment resolves explicit requirements", "batch", "worker", "worker db"},
		{"overlapping selections share one dependency", "pair api worker", "api worker", "api worker db"},
		{"repeated service is idempotent", "api api", "api", "api db"},
		{"reverse references do not start consumers", "metrics", "metrics", "metrics"},
		{"infrastructure alone", "db", "db", "db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"plan"}
			for _, name := range strings.Fields(tc.input) {
				args = append(args, "--service", name)
			}
			var p stackPlan
			s.run(t, 0, &p, args...)
			s.checkPlan(t, p, tc.roots, tc.services)
			s.checkState(t, "", "")
		})
	}
	for _, tc := range []struct{ name, args string }{
		{"unknown service", "--service unknown"},
		{"unknown environment", "--env unknown"},
		{"conflicting selections", "--service batch --service metrics"},
		{"missing private values", "--service secure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.run(t, 1, nil, append([]string{"plan"}, strings.Fields(tc.args)...)...)
			s.checkState(t, "", "")
		})
	}
}

func TestDevstackRelations(t *testing.T) {
	s := newStackLab(t)
	for _, tc := range []struct{ name, requires, uses, consumers, users string }{
		{"api", "db", "metrics", "", ""},
		{"db", "", "", "api worker", ""},
		{"metrics", "", "", "", "api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var info struct {
				Name           string
				Requires, Uses []string
				Consumers      []string `json:"required_by"`
				Users          []string `json:"used_by"`
			}
			s.run(t, 0, &info, "inspect", tc.name)
			if info.Name != tc.name {
				t.Fatalf("inspected %q", info.Name)
			}
			assertNames(t, "requires", info.Requires, tc.requires)
			assertNames(t, "uses", info.Uses, tc.uses)
			assertNames(t, "required_by", info.Consumers, tc.consumers)
			assertNames(t, "used_by", info.Users, tc.users)
		})
	}
}

func TestDevstackPrivateValues(t *testing.T) {
	s := newStackLab(t)
	configured := func(env string, want bool) {
		t.Helper()
		var keys map[string]bool
		s.run(t, 0, &keys, "config", "list", "--service", "secure", "--env", env)
		if !maps.Equal(keys, map[string]bool{"LAB_FIRST": want, "LAB_SECOND": want}) {
			t.Fatalf("%s key states: %v", env, keys)
		}
	}
	var report struct {
		Blocking bool
		Findings []struct{ Level, Key string }
	}
	s.run(t, 1, &report, "doctor", "--service", "secure")
	var missing []string
	for _, f := range report.Findings {
		if f.Level == "blocking" && f.Key != "" {
			missing = append(missing, f.Key)
		}
	}
	if !report.Blocking {
		t.Fatal("missing values must block deployment")
	}
	assertNames(t, "missing", missing, "LAB_FIRST LAB_SECOND")
	s.write(t, "invalid.json", `{"LAB_FIRST":"`+privateMarker+`","PATH":"invalid"}`)
	s.run(t, 1, nil, "config", "import", "--file", "invalid.json")
	configured("local", false)
	s.write(t, "valid.json", `{"LAB_FIRST":"`+privateMarker+`1","LAB_SECOND":"`+privateMarker+`2"}`)
	s.run(t, 0, nil, "config", "import", "--file", "valid.json")
	configured("local", true)
	configured("staging", false)
	s.run(t, 0, nil, "plan", "--service", "secure")
	s.checkState(t, "", "")
}

func TestDevstackLifecycle(t *testing.T) {
	s := newStackLab(t)
	for _, step := range []struct {
		command         string
		code            int
		roots, services string
	}{
		{"up --service api", 0, "api", "api db"},
		{"up --service api", 0, "api", "api db"},
		{"up --service worker", 0, "api worker", "api worker db"},
		{"up --service metrics", 1, "api worker", "api worker db"},
		{"stop --env staging", 1, "api worker", "api worker db"},
		{"stop --service api", 0, "worker", "worker db"},
		{"stop", 0, "", ""},
		{"stop", 0, "", ""},
	} {
		t.Log(step.command)
		s.run(t, step.code, nil, strings.Fields(step.command)...)
		s.checkState(t, step.roots, step.services)
	}
}

func TestDevstackComposeFailureRecovery(t *testing.T) {
	s := newStackLab(t)
	s.run(t, 0, nil, "up", "--service", "api")
	s.checkState(t, "api", "api db")

	original, err := os.ReadFile(filepath.Join(s.dir, "compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer s.write(t, "compose.yml", string(original))
		s.write(t, "compose.yml", "services: [invalid")
		s.run(t, 1, nil, "up", "--service", "worker")
	}()

	s.checkState(t, "api", "api db")
	s.run(t, 0, nil, "up", "--service", "worker")
	s.checkState(t, "api worker", "api worker db")
}
