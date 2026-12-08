package devstack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// TestReport is the outcome of running a service's tests.
type TestReport struct {
	Summary []string `json:"summary"`
	Log     string   `json:"log"`
}

// The filter reaches cmd.exe: only what a Surefire pattern needs, nothing the shell interprets.
var testFilter = regexp.MustCompile(`^[A-Za-z0-9_.*?#+,\[\]-]+$`)

// Test runs the tests of an applied service's Maven recipe in a working copy. It builds no image and deploys nothing, so it
// takes no workspace lock: a long run must not hold up 'up' or 'watch'.
func (e Engine) Test(ctx context.Context, service, worktree, filter string) (TestReport, error) {
	var report TestReport
	if filter != "" && !testFilter.MatchString(filter) {
		return report, fmt.Errorf("invalid test filter %q: use class and method names with * ? # + , . [ ]", filter)
	}
	s, err := e.Status()
	if err != nil {
		return report, err
	}
	if s.Applied == nil {
		return report, errors.New("apply the devstack before testing a service")
	}
	baseline, err := e.appliedSources(s)
	if err != nil {
		return report, err
	}
	e.Manifest, e.Env, e.Source = baseline.Manifest, s.Applied.Environment, s.Source
	c := e.Manifest.Components[service]
	if c.Build == nil || c.Build.Maven == nil {
		return report, fmt.Errorf("%s has no Maven build in the applied manifest", service)
	}
	if err := e.LoadPrivate(); err != nil {
		return report, err
	}
	return e.testMaven(ctx, *c.Build.Maven, service, worktree, filter)
}

func (e Engine) testMaven(ctx context.Context, recipe MavenImage, service, worktree, filter string) (TestReport, error) {
	report := TestReport{Log: filepath.Join(e.Work, "build-logs", service+"-test.log")}
	if err := os.MkdirAll(filepath.Dir(report.Log), 0o700); err != nil {
		return report, err
	}
	if err := os.WriteFile(report.Log, nil, 0o600); err != nil {
		return report, err
	}
	env := e.runtimeEnv()
	env["GITSI_DEVSTACK_BUILD_LOG"] = report.Log
	goals := []string{"test"}
	if filter != "" {
		goals = append(goals, "-Dtest="+filter, "-Dsurefire.failIfNoSpecifiedTests=false")
	}
	_, runErr := e.Run(ctx, worktree, env, nil, mavenCommand(recipe, env, goals...)...)
	raw, err := os.ReadFile(report.Log)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	report.Summary = testSummary(string(raw))
	if runErr != nil {
		// Exec's own cause repeats the log's tail, which the summary already gives in a readable form
		return report, fmt.Errorf("tests of %s failed (log on the hub: %s)", service, report.Log)
	}
	return report, nil
}

var (
	testLine = regexp.MustCompile(`^\[(ERROR|WARNING)\]\s+\S|Tests run:`)
	helpLine = regexp.MustCompile(`Help 1|-> \[Help`)
)

// testSummary keeps Surefire's totals and failures; without a Results block no test ran, so the errors are what matters.
func testSummary(log string) []string {
	lines := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
	start, keep, limit := -1, testLine, 40
	for i, l := range lines {
		if strings.Contains(l, "] Results:") {
			start = i
		}
	}
	if start < 0 {
		start, keep, limit = 0, regexp.MustCompile(`^\[ERROR\]\s+\S`), 15
	}
	var out []string
	for _, l := range lines[start:] {
		if keep.MatchString(l) && !helpLine.MatchString(l) {
			out = append(out, l)
		}
	}
	return slices.Clip(out[:min(len(out), limit)])
}
