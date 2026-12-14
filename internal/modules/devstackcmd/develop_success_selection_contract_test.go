package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopPrintsSuccessfulFollowResult(t *testing.T) {
	_, work := writeAppliedDevProject(t)
	var out, stderr bytes.Buffer
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &stderr}
	old := runDevelopment
	t.Cleanup(func() { runDevelopment = old })
	runDevelopment = func(_ context.Context, engine devstack.Engine, request devstack.Development) (devstack.State, error) {
		if engine.Work != work || request.Action != "follow" || request.Service != "api" || request.Repository != "orders" || request.Port != 0 {
			t.Fatalf("development request engine=%+v request=%+v", engine, request)
		}
		return devstack.State{Applied: &devstack.Plan{
			Environment: "dev",
			Services:    map[string]devstack.ServiceVersion{"api": {Branch: "main", Commit: "0123456789abcdef", DebugPort: 5005}},
		}}, nil
	}

	if err := develop(t.Context(), env, "follow", []string{"-project", "shop", "-service", "api", "-no-proxy"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"shop/api (dev) main @ 0123456789abcdef", "JVM debugger at 127.0.0.1:5005"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("develop output %q does not contain %q", out.String(), want)
		}
	}
}

func TestDevelopPrintsSuccessfulFollowResultAsJSON(t *testing.T) {
	writeAppliedDevProject(t)
	var out, stderr bytes.Buffer
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &stderr, JSON: true}
	old := runDevelopment
	t.Cleanup(func() { runDevelopment = old })
	runDevelopment = func(context.Context, devstack.Engine, devstack.Development) (devstack.State, error) {
		return devstack.State{Applied: &devstack.Plan{
			Environment: "qa",
			Services:    map[string]devstack.ServiceVersion{"api": {Branch: "release", Commit: "abcdef"}},
		}}, nil
	}
	if err := develop(t.Context(), env, "follow", []string{"-project", "shop", "-service", "api", "-no-proxy"}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Project     string                  `json:"project"`
		Environment string                  `json:"environment"`
		Service     string                  `json:"service"`
		Version     devstack.ServiceVersion `json:"version"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("develop JSON %q: %v", out.String(), err)
	}
	if got.Project != "shop" || got.Environment != "qa" || got.Service != "api" || got.Version.Commit != "abcdef" {
		t.Fatalf("develop JSON result = %+v", got)
	}
}

func writeAppliedDevProject(t *testing.T) (root, work string) {
	t.Helper()
	root = t.TempDir()
	work = filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(map[string]any{
		"effective": "snapshot",
		"applied":   devstack.Plan{Environment: "dev", Components: []devstack.Planned{{Name: "api", Kind: "service", Repo: "orders"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	return root, work
}

func TestChooseOneWithTerminalCheckCoversPromptResults(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		json        bool
		want        int
		wantErr     string
	}{
		{name: "second selection", input: "2\n", want: 1},
		{name: "non-number", input: "api\n", wantErr: "invalid service selection"},
		{name: "out of range", input: "3\n", wantErr: "invalid service selection"},
		{name: "json", input: "1\n", json: true, wantErr: "select --project and --service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := pipeInput(t, tc.input)
			var stderr bytes.Buffer
			got, err := chooseOneWithTerminalCheck(&module.Env{Stdin: in, Stderr: &stderr, JSON: tc.json}, []string{"shop/api", "shop/worker"}, func(*os.File) bool { return true })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("selection error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("selection = %d, %v; want %d", got, err, tc.want)
			}
			if !strings.Contains(stderr.String(), "Select a service:") {
				t.Fatalf("selection prompt = %q", stderr.String())
			}
		})
	}

	in := pipeInput(t, "")
	if _, err := chooseOneWithTerminalCheck(&module.Env{Stdin: in, Stderr: io.Discard}, []string{"shop/api"}, func(*os.File) bool { return true }); err == nil {
		t.Fatal("closed input succeeded")
	}
}

func pipeInput(t *testing.T, value string) *os.File {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(write, value); err != nil {
		t.Fatal(err)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { read.Close() })
	return read
}
