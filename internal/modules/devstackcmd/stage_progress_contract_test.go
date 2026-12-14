package devstackcmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/progress"
)

func TestStageProgressMapsVisibleAndPlumbingStages(t *testing.T) {
	cases := []struct {
		stage, label, state string
		shown               bool
	}{
		{"validate", "Resolve", "ready", true},
		{"build", "Build", "built", true},
		{"infrastructure and jobs", "Infra", "healthy", true},
		{"update infrastructure", "Infra", "healthy", true},
		{"services", "Services", "healthy", true},
		{"stage result", "", "", false},
	}
	for _, tc := range cases {
		label, state, shown := phaseOf(tc.stage)
		if label != tc.label || state != tc.state || shown != tc.shown {
			t.Errorf("phaseOf(%q) = %q, %q, %v", tc.stage, label, state, shown)
		}
	}

	var out bytes.Buffer
	steps := progress.New(progress.Options{Out: &out}).Steps()
	stage := stageProgress(steps)
	var err error
	stage("validate")(&err)
	err = errors.New("compose failed")
	stage("build")(&err)
	// Plumbing stages have no visible row, and their failure must not replace the last visible phase.
	stage("stage result")(&err)
	steps.Close()

	got := out.String()
	if !strings.Contains(got, "Resolve") || !strings.Contains(got, "ready") {
		t.Errorf("successful phase missing from output: %q", got)
	}
	if !strings.Contains(got, "Build") || !strings.Contains(got, "failed") {
		t.Errorf("failed phase missing from output: %q", got)
	}
	if strings.Contains(got, "stage result") {
		t.Errorf("plumbing stage emitted a visible row: %q", got)
	}
}
