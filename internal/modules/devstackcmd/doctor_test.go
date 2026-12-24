package devstackcmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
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
	printDoctor(&out, "shop", "dev", got, map[string]string{"PW": "the database password"})
	for _, want := range []string{"1 hub value(s) missing or invalid (run it on the edge or the hub)", "gitsi devstack config set <KEY> --project shop --env dev", "1 edge value(s) missing or invalid (run it on the edge)", "MQ_ADDR", "the database password", "Warning: w-hub -> gitsi devstack register (on the hub)", "2 problem(s) block up."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "sources") {
		t.Errorf("the report must not list searched files:\n%s", out.String())
	}
}

func TestDoctorGroupsAKeyAcrossComponentsAndKeepsOtherProblemsOnOneLine(t *testing.T) {
	long := errors.New("auth-api: required variable PG_USER is missing (sources: a.yml, b.env, hub:private/x.json)")
	findings := []devstack.Finding{
		devstack.BlockingFinding("hub", long),
		devstack.BlockingFinding("hub", errors.New("rules-api: required variable PG_USER is missing (sources: a.yml)")),
		devstack.BlockingFinding("edge", errors.New("broker-core: HTTP Core message broker protocol check failed")),
	}
	var out bytes.Buffer
	printDoctor(&out, "shop", "dev", doctorReport(findings, "shop", "dev"), nil)
	want := "1 hub value(s) missing or invalid (run it on the edge or the hub):\n  gitsi devstack config set <KEY> --project shop --env dev\n    PG_USER  auth-api, rules-api\nOn the edge: broker-core: HTTP Core message broker protocol check failed\nshop (dev): 2 problem(s) block up.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestStopSaysWhatKeepsRunningAndHowToStopAll(t *testing.T) {
	s := devstack.State{Applied: &devstack.Plan{Components: []devstack.Planned{
		{Name: "db", Kind: "infra", Reasons: []string{"required by api"}},
		{Name: "mq", Kind: "remote"},
	}}}
	var out bytes.Buffer
	printStillRunning(&module.Env{Stdout: &out}, s, []string{"db", "web"}, "shop", "dev", false)
	for _, want := range []string{"Not stopped: db, because what keeps running needs it (required by api).", "Still running: db (required by api)", "gitsi devstack stop --project shop --env dev"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "mq") {
		t.Errorf("a remote destination is not a running component: %s", out.String())
	}
	out.Reset()
	printStillRunning(&module.Env{Stdout: &out}, devstack.State{Applied: &devstack.Plan{}}, []string{"db"}, "", "dev", false)
	if out.Len() != 0 {
		t.Errorf("nothing left, nothing said: %q", out.String())
	}
}

func TestFixValuesAsksForEachKeyOnceAndStoresThemWhereTheyBelong(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "p", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Private:  "private/p.json",
		Targets:  map[string]devstack.Target{"soap": {AddressVar: "SOAP_ADDR"}},
		Required: map[string][]string{"app": {"PW", "TOKEN"}},
	}}}}
	findings := []devstack.Finding{
		devstack.BlockingFinding("hub", errors.New("a: required variable PW is missing (sources: x)")),
		devstack.BlockingFinding("hub", errors.New("b: required variable PW is missing (sources: x)")),
		devstack.BlockingFinding("hub", errors.New("a: required variable TOKEN is missing")),
		devstack.BlockingFinding("edge", errors.New("soap: edge variable SOAP_ADDR must supply a valid host:port")),
	}
	var out, errOut bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("pw-secret\n\n"), Stdout: &out, Stderr: &errOut}
	n, err := fixValues(t.Context(), env, e, false, "", "", findings)
	if err != nil || n != 1 {
		t.Fatalf("stored %d, %v", n, err)
	}
	raw, _ := os.ReadFile(filepath.Join(work, "private", "p.json"))
	if !strings.Contains(string(raw), `"PW": "pw-secret"`) || strings.Contains(string(raw), "TOKEN") {
		t.Fatalf("private values = %s", raw)
	}
	asked := errOut.String()
	if strings.Count(asked, "PW (") != 1 || !strings.Contains(asked, "PW (a, b, hidden; empty to skip)") ||
		!strings.Contains(asked, "SOAP_ADDR is read by the edge") || strings.Contains(asked, "pw-secret") {
		t.Fatalf("prompts = %q", asked)
	}
}

func TestFixValuesTakesOnlyTheNeededKeysFromAFile(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "p", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Private:  "private/p.json",
		Required: map[string][]string{"app": {"PW", "TOKEN"}},
	}}}}
	file := filepath.Join(t.TempDir(), "v.env")
	os.WriteFile(file, []byte("PW=from-file\nUNRELATED=x\n"), 0o600)
	findings := []devstack.Finding{
		devstack.BlockingFinding("hub", errors.New("a: required variable PW is missing")),
		devstack.BlockingFinding("hub", errors.New("a: required variable TOKEN is missing")),
	}
	env := &module.Env{Stdin: strings.NewReader("tok\n"), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if n, err := fixValues(t.Context(), env, e, false, "", file, findings); err != nil || n != 2 {
		t.Fatalf("stored %d, %v", n, err)
	}
	raw, _ := os.ReadFile(filepath.Join(work, "private", "p.json"))
	if !strings.Contains(string(raw), "from-file") || !strings.Contains(string(raw), `"TOKEN": "tok"`) || strings.Contains(string(raw), "UNRELATED") {
		t.Fatalf("private values = %s", raw)
	}
}
