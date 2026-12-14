package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestRunTestsReportsAppliedMavenResultsOnSuccessAndFailure(t *testing.T) {
	work, tree := t.TempDir(), t.TempDir()
	const snap = "snapshot"
	dir := filepath.Join(work, snap)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const state = `{"effective":"snapshot","applied":{"environment":"dev"}}`
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	const baseline = `{"Manifest":{"environments":{"dev":{}},"components":{"api":{"build":{"maven":{"java":"21"}}}}}}`
	if err := os.WriteFile(filepath.Join(dir, ".build-sources.json"), []byte(baseline), 0o600); err != nil {
		t.Fatal(err)
	}
	const summary = "[INFO] Tests run: 1"
	for _, fail := range []bool{false, true} {
		name := "text on success"
		if fail {
			name = "JSON report on failure"
		}
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			env := &module.Env{Stdout: &out, Stderr: io.Discard, JSON: fail, Quiet: true}
			e := devstack.Engine{Work: work, Run: func(_ context.Context, dir string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if dir != tree || !strings.Contains(strings.Join(args, " "), "mvn -B test -Dtest=ExampleTest") {
					t.Fatalf("Maven called in %q with %v", dir, args)
				}
				if err := os.WriteFile(env["GITSI_DEVSTACK_BUILD_LOG"], []byte("[INFO] Results:\n"+summary+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if fail {
					return nil, errors.New("fixture failed")
				}
				return nil, nil
			}}
			err := runTests(t.Context(), env, e, "api", tree, "ExampleTest")
			if fail {
				var report devstack.TestReport
				if err == nil || !strings.Contains(err.Error(), "tests of api failed") || json.Unmarshal(out.Bytes(), &report) != nil ||
					len(report.Summary) != 1 || report.Summary[0] != summary || !strings.HasSuffix(report.Log, "api-test.log") {
					t.Fatalf("failed tests returned %v and output %q", err, out.String())
				}
			} else if err != nil || !strings.Contains(out.String(), summary) || !strings.Contains(out.String(), "api: tests passed") {
				t.Fatalf("successful tests returned %v and output %q", err, out.String())
			}
		})
	}
}
