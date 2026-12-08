package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMavenTestsRunInTheWorktreeAndReportOnlyResults(t *testing.T) {
	var gotDir string
	var gotArgs []string
	e := Engine{Work: t.TempDir(), Run: func(_ context.Context, dir string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		gotDir, gotArgs = dir, args
		log := "[ERROR] noise before\n[INFO] Results:\n[ERROR]   FooTest.bar:12 expected 1\n[ERROR] Tests run: 3, Failures: 1\n[ERROR] -> [Help 1]\n"
		if err := os.WriteFile(env["GITSI_DEVSTACK_BUILD_LOG"], []byte(log), 0o600); err != nil {
			return nil, err
		}
		return nil, errors.New("exit status 1")
	}}
	report, err := e.testMaven(t.Context(), MavenImage{Java: "21"}, "svc", "tree", "FooTest#bar")
	if err == nil {
		t.Fatal("failing tests must fail the command")
	}
	want := []string{"[ERROR]   FooTest.bar:12 expected 1", "[ERROR] Tests run: 3, Failures: 1"}
	if !slices.Equal(report.Summary, want) {
		t.Fatalf("summary: %q", report.Summary)
	}
	line := strings.Join(gotArgs, " ")
	if gotDir != "tree" || !strings.Contains(line, "mvn -B test -Dtest=FooTest#bar") || !strings.Contains(line, "-Dfmt.skip=true") {
		t.Fatalf("%s: %s", gotDir, line)
	}
	if got := testSummary("[ERROR] cannot compile\n[INFO] done\n"); !slices.Equal(got, []string{"[ERROR] cannot compile"}) {
		t.Fatalf("without results: %q", got)
	}
}

func TestMavenTestFilterCannotReachTheShell(t *testing.T) {
	for _, filter := range []string{"a&calc", "a|b", "a>b", "%PATH%", "a b", "a^b", `a"b`} {
		if _, err := (Engine{Work: t.TempDir()}).Test(t.Context(), "svc", "tree", filter); err == nil || !strings.Contains(err.Error(), "invalid test filter") {
			t.Errorf("%q must be refused: %v", filter, err)
		}
	}
}
