package remote

import (
	"context"
	"encoding/base64"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func decodePS(t *testing.T, enc string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}

func TestEncodePSRoundTrip(t *testing.T) {
	in := "Write-Output 'ñandú'; exit 3"
	if got := decodePS(t, encodePS(in)); got != in {
		t.Fatalf("%q", got)
	}
}

func TestStartScriptIsSafeAndAbortsOnError(t *testing.T) {
	cmd := "echo 'hello'; $x = \"with quotes\""
	s := startScript("C:/Users/user/gitsi/jobs", "abcd1234", "C:/work", cmd)
	// 1) on any error it must abort before reporting STARTED (in a real test, New-Item failed silently)
	if !strings.HasPrefix(s, "$ErrorActionPreference = 'Stop'") {
		t.Error("the script must abort on the first error")
	}
	// 2) New-Item does not accept -LiteralPath in PowerShell 5.1
	if strings.Contains(s, "New-Item") {
		t.Error("do not use New-Item -LiteralPath (it does not exist in PowerShell 5.1)")
	}
	// 3) the user's command never appears in clear on the command line: it goes encoded
	if strings.Contains(s, "with quotes") || strings.Contains(s, "echo 'hello'") {
		t.Error("the command must travel encoded, not in clear")
	}
	// 4) it is started through WMI (outside the SSH session's process tree)
	if !strings.Contains(s, "Win32_Process") || !strings.Contains(s, "STARTED|abcd1234|") {
		t.Error("it must be started with WMI and report the id")
	}
	// 5) the encoded command includes cwd and the exit code logic
	i := strings.Index(s, "cmd.enc\" -Value '") + len("cmd.enc\" -Value '")
	j := strings.Index(s[i:], "'")
	inner := decodePS(t, s[i:i+j])
	for _, want := range []string{"Set-Location -LiteralPath 'C:/work'", cmd, "$LASTEXITCODE"} {
		if !strings.Contains(inner, want) {
			t.Errorf("missing %q in the encoded command: %q", want, inner)
		}
	}
	if strings.Contains(s, "\n") {
		t.Error("a single line: it travels as an ssh argument")
	}
}

func TestExeName(t *testing.T) {
	cases := map[string]string{"docker compose up": "docker", "C:\\x\\a.exe -v": "C:\\x\\a.exe", "$(evil) x": "evil", "": "?", ";;; x": "?"}
	for in, want := range cases {
		if got := exeName(in); got != want {
			t.Errorf("exeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseJobsAndLogs(t *testing.T) {
	jobs := parseJobs("JOB|aaaaaaaa|running||2026-11-16T22:00:00-05:00|docker\r\nJOB|bbbbbbbb|exited|5|2026-11-16T21:00:00-05:00|make\r\nnoise\r\n")
	// sorted by start: make (21:00) before docker (22:00)
	if len(jobs) != 2 || jobs[1].State != "running" || jobs[0].Exit != "5" || jobs[0].Exe != "make" {
		t.Fatalf("%+v", jobs)
	}
	c, err := parseLogs("STATE|exited|5|11\r\nDATA|" + base64.StdEncoding.EncodeToString([]byte("hello\nend")) + "\r\n")
	if err != nil || c.State != "exited" || c.Exit != "5" || c.Offset != 11 || string(c.Data) != "hello\nend" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ := parseLogs("NOJOB\r\n"); !c.NoJob {
		t.Error("NOJOB")
	}
	if _, err := parseLogs("garbage"); err == nil {
		t.Error("an unexpected answer must fail")
	}
}

func TestLastLines(t *testing.T) {
	if got := lastLines("a\nb\nc\n", 2); got != "b\nc\n" {
		t.Fatalf("%q", got)
	}
	if got := lastLines("a\nb", 5); got != "a\nb" {
		t.Fatalf("%q", got)
	}
}

func TestIDValidation(t *testing.T) {
	for _, ok := range []string{"abcd1234", "00000000"} {
		if checkID(ok) != nil {
			t.Errorf("%s valid", ok)
		}
	}
	for _, bad := range []string{"", "abc", "ABCD1234", "abcd123g", "../../x", "abcd1234; calc"} {
		if checkID(bad) == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

type runTr struct {
	cmds []string
	out  string
}

func (r *runTr) Run(_ context.Context, c string) (transport.Result, error) {
	r.cmds = append(r.cmds, c)
	return transport.Result{Stdout: r.out}, nil
}
func (r *runTr) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (r *runTr) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}

func envWith(t *testing.T, tr transport.Transport) *module.Env {
	e, _ := env(t, tr)
	e.Config.Policy.AllowExec = true // the job commands declare it; app checks it before they run
	e.LayoutFn = func(context.Context) (layout.Layout, error) {
		return layout.ForHub(&config.Config{ReposDir: "C:/Users/user/repos"}, "C:/Users/user"), nil
	}
	return e
}

// A job argument that is neither a list number nor an id fails at once: no layout query, no command on the hub.
func TestJobArgumentsAreValidatedBeforeConnecting(t *testing.T) {
	m := mod{take: func(context.Context, *module.Env, string, string) (string, error) { return "", nil }}
	for name, call := range map[string]func(*module.Env, string) error{
		"logs": func(e *module.Env, a string) error { return logsCmd(context.Background(), e, []string{a}) },
		"stop": func(e *module.Env, a string) error { return stopCmd(context.Background(), e, []string{a}) },
		"get": func(e *module.Env, a string) error {
			return m.jobGet(context.Background(), e, []string{a, "TestResults"})
		},
	} {
		for _, bad := range []string{"abc", "0", "1234", "deadbeef0", "DEADBEE", "../x"} {
			tr := &runTr{}
			e, _ := env(t, tr)
			asked := false
			e.LayoutFn = func(context.Context) (layout.Layout, error) { asked = true; return layout.Layout{}, nil }
			err := call(e, bad)
			if err == nil || !strings.Contains(err.Error(), "invalid job") || asked || len(tr.cmds) != 0 {
				t.Errorf("%s %q: err=%v asked=%v cmds=%d", name, bad, err, asked, len(tr.cmds))
			}
		}
	}
	for _, ok := range []string{"1", "12", "deadbeef", "0a1b2c3d"} {
		if err := checkJobArg(ok); err != nil {
			t.Errorf("%q must be accepted: %v", ok, err)
		}
	}
}

func TestRunBGReportsFailureWhenHubDoesNotConfirm(t *testing.T) {
	tr := &runTr{out: "Exception: something failed"}
	e := envWith(t, tr)
	if err := runBG(context.Background(), e, "", "echo hola"); err == nil || !strings.Contains(err.Error(), "could not start") {
		t.Fatalf("without STARTED it must fail: %v", err)
	}
}

func TestRunBGAndLimits(t *testing.T) {
	tr := &runTr{}
	e := envWith(t, tr)
	tr.out = "" // filled with the real id after generating the script
	if err := runBG(context.Background(), e, "", strings.Repeat("x", maxCommandLen+1)); err == nil {
		t.Error("a command that is too long must be rejected")
	}
	if len(tr.cmds) != 0 {
		t.Error("it must not contact the hub")
	}
	e.LayoutFn = nil
	if err := runBG(context.Background(), e, "", "x"); err == nil {
		t.Error("without the hub's layout")
	}
}

func TestJobsCommandsDeclarePolicy(t *testing.T) {
	for _, c := range New(nil).Commands() {
		switch c.Name {
		case "run", "jobs", "logs", "stop":
			if c.Feature != policy.Exec || !c.NeedsHub || c.Roles != module.Edge || c.Hidden {
				t.Errorf("%s: %+v", c.Name, c)
			}
		}
	}
}

// The jobs folder is the hub's own (its layout): the edge sends none, so it cannot point the hub's scripts elsewhere.
func TestJobsDirIsTheHubsOwn(t *testing.T) {
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, "D:/h"
	got, err := hubJobsDir(context.Background(), &module.Env{Config: cfg})
	if want := layout.ForHub(cfg, "C:/Users/x").Jobs; err != nil || got != want || !strings.HasPrefix(got, "D:/h/") {
		t.Fatalf("%q %v (want %q)", got, err, want)
	}
}

// A hub that never started a job has no jobs folder: the list is empty, without running PowerShell (which would fail on it).
func TestJobsListOfAHubWithoutJobsFolder(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	never := func(context.Context, string) (string, error) { t.Fatal("no script may run"); return "", nil }
	got, err := module.IndexHubOps(jobOps(never))["jobs.list"].Run(context.Background(), hubEnvFor(nil), nil, nil)
	if jobs, ok := got.([]Job); err != nil || !ok || len(jobs) != 0 {
		t.Fatalf("%#v %v", got, err)
	}
}

// The hub validates a job request itself (the edge may be anything), and a start repeated with the same id after its answer
// was lost finds the job instead of starting a second one.
func TestJobOpsValidateAndStartOnce(t *testing.T) {
	tr := &runTr{}
	e := envWith(t, tr)
	call := func(op string, args any) error { return e.CallHub(context.Background(), op, args, nil, nil) }
	e.Config.Policy.AllowExec = true
	for name, a := range map[string]startArgs{
		"id":      {ID: "x'; calc", Command: "echo"},
		"cwd":     {ID: "aaaaaaaa", Cwd: "C:/x'; calc", Command: "echo"},
		"command": {ID: "aaaaaaaa", Command: strings.Repeat("x", maxCommandLen+1)},
	} {
		if err := call("jobs.start", a); err == nil || !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "longer") || len(tr.cmds) != 0 {
			t.Fatalf("%s: %v, scripts %d", name, err, len(tr.cmds))
		}
	}
	if err := call("jobs.logs", logsArgs{ID: "../../x"}); err == nil || len(tr.cmds) != 0 {
		t.Fatalf("logs: %v", err)
	}
	tr.out = "STARTED|bbbbbbbb|42"
	if err := call("jobs.start", startArgs{ID: "bbbbbbbb", Command: "echo"}); err != nil || len(tr.cmds) != 1 {
		t.Fatalf("%v %d", err, len(tr.cmds))
	}
	// the job's folder now exists on the hub (the real script creates it)
	dir, _ := hubJobsDir(context.Background(), hubEnvFor(e))
	if err := os.MkdirAll(filepath.Join(filepath.FromSlash(dir), "bbbbbbbb"), 0o755); err != nil {
		t.Fatal(err)
	}
	var again startResult
	if err := e.CallHub(context.Background(), "jobs.start", startArgs{ID: "bbbbbbbb", Command: "echo"}, &again, nil); err != nil || !again.Existing || len(tr.cmds) != 1 {
		t.Fatalf("a repeated start must not start again: %+v %v %d", again, err, len(tr.cmds))
	}
}
