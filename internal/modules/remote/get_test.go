package remote

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestGetPathMustStayInsideTheWorkingClone(t *testing.T) {
	for _, ok := range []string{"TestResults", "bin/Release/app.zip", `out\report.xml`, "./a/../b"} {
		if err := checkGetPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"..", "../out", `..\out`, "a/../../out", "C:/Windows", `C:\x`, "/etc"} {
		if err := checkGetPath(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// The hub's script, really in PowerShell: with the path present it calls the hub's gitsi (here, a .cmd that answers like it);
// without it, it says NOPATH.
func TestGetScriptRealPowerShell(t *testing.T) {
	needWindows(t)
	dir := filepath.ToSlash(t.TempDir())
	bin := dir + "/gitsi.cmd"
	os.WriteFile(filepath.FromSlash(bin), []byte("@echo Left for the edge: %2 (file, 1 B)  id 0123456789abcdef\r\n"), 0o755)
	os.WriteFile(filepath.FromSlash(dir+"/report.xml"), []byte("x"), 0o644)
	if out := runPS(t, getScript(bin, dir+"/report.xml")); !strings.Contains(out, "id 0123456789abcdef") || !strings.Contains(out, "report.xml") {
		t.Fatalf("%s", out)
	}
	if out := runPS(t, getScript(bin, dir+"/missing")); !strings.Contains(out, "NOPATH") {
		t.Fatalf("%s", out)
	}
}

// getHub prepares the real clone (localHub), simulates the run with an exit code and answers -get's script.
type getHub struct {
	jobsHub
	code   int
	getRan string
}

func (h *getHub) Run(ctx context.Context, script string) (transport.Result, error) {
	if strings.Contains(script, "' send $p") {
		h.getRan = script
		return transport.Result{Stdout: "Left for the edge: TestResults (dir, 2 KiB)  id 0123456789abcdef\r\n"}, nil
	}
	return h.jobsHub.Run(ctx, script)
}
func (h *getHub) Exec(_ context.Context, command string, _, _ io.Writer) (int, error) {
	h.exec = command
	return h.code, nil
}

func TestRunRepoGetBringsTheResultEvenIfTheCommandFails(t *testing.T) {
	needWindows(t)
	hub := &getHub{code: 3}
	e, _, work := repoRig(t, hub)
	e.Config.Policy.AllowTake = true
	var gotID, gotDir string
	take := func(_ context.Context, _ *module.Env, id, dir string) (string, error) {
		gotID, gotDir = id, dir
		return filepath.Join(dir, "TestResults"), nil
	}
	err := runWith(context.Background(), e, []string{"-repo", "-get", "TestResults", "dotnet", "test"}, take)
	var xe *module.ExitError
	if !errors.As(err, &xe) || xe.Code != 3 {
		t.Fatalf("the command's exit code is returned: %v", err)
	}
	if !strings.Contains(hub.getRan, "'"+work+"/TestResults'") || gotID != "0123456789abcdef" || !strings.HasSuffix(gotDir, filepath.Join("Downloads", "gitsi")) {
		t.Fatalf("it leaves the clone's path in the outbox and brings it to Downloads: %q %q %q", hub.getRan, gotID, gotDir)
	}
}

// The hub validates run.prepare and run.get itself (the edge may be anything): a bad request never runs a script, and the folder
// always comes from the hub's layout or its own job record.
func TestRunOpsValidateOnTheHub(t *testing.T) {
	tr := &runTr{}
	e := envWith(t, tr)
	e.Config.Policy.AllowTake = true
	call := func(op string, args any) error { return e.CallHub(context.Background(), op, args, nil, nil) }
	for name, c := range map[string]struct {
		op   string
		args any
	}{
		"prepare name":  {"run.prepare", prepareArgs{Name: "x';calc"}},
		"prepare path":  {"run.prepare", prepareArgs{Name: "../x"}},
		"get no folder": {"run.get", getArgs{Path: "out"}},
		"get both":      {"run.get", getArgs{Repo: "proy", Job: "aaaaaaa1", Path: "out"}},
		"get repo":      {"run.get", getArgs{Repo: "x';calc", Path: "out"}},
		"get job":       {"run.get", getArgs{Job: "../x", Path: "out"}},
		"get outside":   {"run.get", getArgs{Repo: "proy", Path: "../../secret"}},
		"get absolute":  {"run.get", getArgs{Repo: "proy", Path: "C:/Windows"}},
		"get quote":     {"run.get", getArgs{Repo: "proy", Path: "a'; calc"}},
	} {
		var he *hubop.Error
		if err := call(c.op, c.args); !errors.As(err, &he) || he.Code != hubop.CodeInvalid || len(tr.cmds) != 0 {
			t.Errorf("%s: %v, scripts %d", name, err, len(tr.cmds))
		}
	}
	// a job the hub does not have: it lists its jobs, and leaves nothing in the outbox
	tr.out = jobsListing
	if err := call("run.get", getArgs{Job: "ddddddd4", Path: "out"}); err == nil || !strings.Contains(err.Error(), "no job ddddddd4") || len(tr.cmds) != 1 {
		t.Fatalf("%v %q", err, tr.cmds)
	}
	tr.cmds = nil
	if err := call("run.get", getArgs{Job: "aaaaaaa1", Path: "TestResults"}); err == nil || !strings.Contains(tr.cmds[len(tr.cmds)-1], "'C:/Users/user/gitsi/work/proy/TestResults'") {
		t.Fatalf("the job's folder comes from its record on the hub: %v %q", err, tr.cmds)
	}
	// without take on the edge, run.get never leaves it
	e.Config.Policy.AllowTake = false
	tr.cmds = nil
	if err := call("run.get", getArgs{Repo: "proy", Path: "out"}); err == nil || !strings.Contains(err.Error(), "take") || len(tr.cmds) != 0 {
		t.Fatalf("%v %d", err, len(tr.cmds))
	}
}

func TestRunGetChecks(t *testing.T) {
	take := func(context.Context, *module.Env, string, string) (string, error) { return "", nil }
	e, _ := env(t, &getHub{})
	if err := runWith(context.Background(), e, []string{"-get", "x", "make"}, take); err == nil || !strings.Contains(err.Error(), "goes with -repo") {
		t.Fatalf("%v", err)
	}
	if err := runWith(context.Background(), e, []string{"-repo", "-get", "../x", "make"}, take); err == nil || !strings.Contains(err.Error(), "relative path") {
		t.Fatalf("%v", err)
	}
	hub := &getHub{}
	e, _, _ = repoRig(t, hub)
	e.Config.Policy.AllowTake = false
	if err := runWith(context.Background(), e, []string{"-repo", "-get", "TestResults", "make"}, take); err == nil || !strings.Contains(err.Error(), "take") || hub.exec != "" {
		t.Fatalf("without take nothing runs: %v (exec=%q)", err, hub.exec)
	}
}
