package devstackcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDoctorReportOrdersFixesAndBuildsTheCommands(t *testing.T) {
	findings := []devstack.Finding{
		{Side: "edge", Level: "warning", Message: "w-edge"},
		{Side: "edge", Level: "blocking", Message: "b-edge", Key: "MQ_ADDR"},
		{Side: "hub", Level: "blocking", Message: "b-hub", Key: "PW"},
		{Side: "hub", Level: "warning", Message: "w-hub", Fix: "gitsi devstack register"},
	}
	got := doctorReport(findings, "shop", "dev")
	order := []string{"b-hub", "b-edge", "w-hub", "w-edge"}
	for i, want := range order {
		if got[i].Message != want {
			t.Fatalf("position %d = %s, want %s", i, got[i].Message, want)
		}
	}
	if got[0].Fix != "gitsi devstack config set PW --project shop --env dev" || got[2].Fix != "gitsi devstack register" {
		t.Fatalf("fixes = %q, %q", got[0].Fix, got[2].Fix)
	}
	if findings[0].Message != "w-edge" {
		t.Fatal("the caller's slice must not be reordered")
	}
	var out bytes.Buffer
	printDoctor(&out, "shop", "dev", got)
	for _, want := range []string{"[blocking] hub: b-hub", "fix (run on the hub): gitsi devstack config set PW", "2 problem(s) block up, 2 warning(s)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

func TestStopSaysWhatKeepsRunningAndHowToStopAll(t *testing.T) {
	s := devstack.State{Applied: &devstack.Plan{Components: []devstack.Planned{
		{Name: "db", Kind: "infra", Reasons: []string{"required by api"}},
		{Name: "mq", Kind: "remote"},
	}}}
	var out bytes.Buffer
	printStillRunning(&module.Env{Stdout: &out}, s, "shop", "dev", false)
	for _, want := range []string{"Still running: db (required by api)", "gitsi devstack stop --project shop --env dev"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "mq") {
		t.Errorf("a remote destination is not a running component: %s", out.String())
	}
	out.Reset()
	printStillRunning(&module.Env{Stdout: &out}, devstack.State{Applied: &devstack.Plan{}}, "", "dev", false)
	if out.Len() != 0 {
		t.Errorf("nothing left, nothing said: %q", out.String())
	}
}
