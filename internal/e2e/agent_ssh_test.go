package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// agentPair is a hub and an edge with their own profiles, both driven through the real binary as separate processes.
type agentPair struct {
	bin, hubHome, edgeHome string
}

func newAgentPair(t *testing.T, policy map[string]any) *agentPair {
	t.Helper()
	portS, key, hubHome := os.Getenv("GITSI_E2E_SSH_PORT"), os.Getenv("GITSI_E2E_SSH_KEY"), os.Getenv("GITSI_E2E_SSH_HUBHOME")
	if portS == "" || key == "" || hubHome == "" {
		t.Skip("requires the disposable OpenSSH server from scripts/e2e-ssh.ps1")
	}
	port, _ := strconv.Atoi(portS)
	p := &agentPair{bin: filepath.Join(t.TempDir(), "gitsi.exe"), hubHome: hubHome, edgeHome: t.TempDir()}
	buildGitsi(t, p.bin)
	buildGitsi(t, filepath.Join(hubHome, ".gitsi", "gitsi.exe"))
	for home, cfg := range map[string]map[string]any{
		hubHome: {"version": 1, "role": "hub"},
		p.edgeHome: {"version": 1, "role": "edge", "policy": policy,
			"hub": map[string]any{"host": "127.0.0.1", "user": os.Getenv("USERNAME"), "port": port, "key_file": key}},
	} {
		data, _ := json.Marshal(cfg)
		if err := os.MkdirAll(filepath.Join(home, ".gitsi"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitsi", "config.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// command is gitsi on the machine whose profile is home, with itself on the PATH.
func (p *agentPair) command(home string, args ...string) *exec.Cmd {
	cmd := exec.Command(p.bin, args...)
	cmd.Env = append(os.Environ(), "USERPROFILE="+home, "HOME="+home, "PATH="+filepath.Dir(p.bin)+";"+os.Getenv("PATH"))
	return cmd
}

// hub runs gitsi on the hub.
func (p *agentPair) hub(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := p.command(p.hubHome, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := procx.Background(cmd).Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errb.String()
}

func waitScreen(t *testing.T, screen *lockedBuf, text string) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(screen.String(), text); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%q never appeared:\n%s", text, screen.String())
		}
	}
}

// TestAgentExecThroughRealOpenSSH drives an agent session with the real binary on both sides: what the hub's `agent run` asks for
// runs in the edge's process, through the SSH session the edge opened.
func TestAgentExecThroughRealOpenSSH(t *testing.T) {
	p := newAgentPair(t, map[string]any{"allow_agent_exec": true, "allow_send": true, "audit": true})

	if code, _, errb := p.hub(t, "agent", "run", "whoami"); code != 11 || !strings.Contains(errb, "gitsi agent open") {
		t.Fatalf("without a session: %d %s", code, errb)
	}

	work := filepath.Join(t.TempDir(), "carpeta ñ")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	edge := p.command(p.edgeHome, "agent", "open")
	var screen lockedBuf
	edge.Dir, edge.Stdout, edge.Stderr = work, &screen, &screen
	stop, err := procx.StartTree(procx.Background(edge))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); _ = edge.Wait() }()
	deadline := time.Now().Add(40 * time.Second)
	for {
		if _, out, _ := p.hub(t, "--json", "agent", "ls"); strings.Contains(out, `"edge"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the session did not open:\n%s", screen.String())
		}
		time.Sleep(200 * time.Millisecond)
	}

	code, out, errb := p.hub(t, "agent", "run", "-shell", "powershell", "Set-Content -Encoding utf8 nota.txt 'áé'; 'salida ñ'; [Console]::Error.WriteLine('aviso'); exit 7")
	if code != 7 || out != "salida ñ\n" || errb != "aviso\n" {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(work, "nota.txt")); err != nil {
		t.Fatalf("it did not run in the folder of agent open: %v", err)
	}
	if code, out, errb := p.hub(t, "agent", "run", "--", "git", "--version"); code != 0 || !strings.HasPrefix(out, "git version ") {
		t.Fatalf("%d %q %q", code, out, errb)
	}

	start := time.Now()
	code, out, _ = p.hub(t, "--json", "agent", "run", "-timeout", "2s", "ping", "-n", "60", "127.0.0.1")
	var res struct {
		Error  string `json:"error"`
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != 17 || res.Error != "timeout" || res.Stdout == "" || time.Since(start) > 30*time.Second {
		t.Fatalf("%d %v %s", code, err, out)
	}

	// more than the window of a stream, through a real ssh
	if code, out, errb := p.hub(t, "agent", "run", "-shell", "powershell", "$l = 'x' * 99; 1..20000 | ForEach-Object { $l }"); code != 0 || len(out) != 2000000 {
		t.Fatalf("%d, %d bytes, %q", code, len(out), errb)
	}

	// a file of the edge, with send and take
	code, out, errb = p.hub(t, "agent", "run", "gitsi", "send", "nota.txt")
	id := regexp.MustCompile(`id ([0-9a-f]{16})`).FindStringSubmatch(out)
	if code != 0 || id == nil {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	dest := t.TempDir()
	if code, out, errb := p.hub(t, "take", "-dir", dest, id[1]); code != 0 {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "nota.txt")); err != nil || !strings.Contains(string(data), "áé") {
		t.Fatalf("%q %v", data, err)
	}

	// gitsi is updated on the edge while a command runs: the command ends, and the session goes on with the new version
	slow := make(chan string, 1)
	go func() {
		code, out, errb := p.hub(t, "agent", "run", "-shell", "powershell", "Start-Sleep 35; 'whole'")
		slow <- fmt.Sprintf("%d %q %q", code, out, errb)
	}()
	waitScreen(t, &screen, "Start-Sleep 35")
	if err := os.Rename(p.bin, p.bin+".old"); err != nil {
		t.Fatal(err)
	}
	buildGitsiVersion(t, p.bin, "99.0.0")
	if got := <-slow; got != `0 "whole\n" ""` {
		t.Fatalf("the update cut the command: %s", got)
	}
	waitScreen(t, &screen, "this session changes to the new version")
	for changed := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		if _, out, _ := p.hub(t, "--json", "agent", "ls"); strings.Contains(out, "99.0.0") {
			t.Logf("open with the new version %s after the notice", time.Since(changed).Round(100*time.Millisecond))
			break
		}
		if time.Since(changed) > 40*time.Second {
			t.Fatalf("the session did not open again:\n%s", screen.String())
		}
	}
	if code, out, errb := p.hub(t, "agent", "run", "--", "git", "--version"); code != 0 || !strings.HasPrefix(out, "git version ") {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	deadline = time.Now().Add(40 * time.Second)

	// the edge goes away in the middle of a command
	ended := make(chan int, 1)
	go func() { code, _, _ := p.hub(t, "agent", "run", "ping", "-n", "60", "127.0.0.1"); ended <- code }()
	for pings := strings.Count(screen.String(), "ping"); strings.Count(screen.String(), "ping") == pings; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline.Add(60 * time.Second)) {
			t.Fatal("the last command did not start")
		}
	}
	stop()
	select {
	case code := <-ended:
		if code != 11 {
			t.Fatalf("a lost session gives 11, not %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the hub did not notice that the edge left")
	}
	if code, _, _ := p.hub(t, "agent", "run", "whoami"); code != 11 {
		t.Fatalf("the session is closed: %d", code)
	}
	log, _ := os.ReadFile(filepath.Join(p.edgeHome, ".gitsi", "audit.log"))
	if !strings.Contains(string(log), "git --version") || !strings.Contains(string(log), "stopped: timeout") {
		t.Fatalf("the edge's record:\n%s", log)
	}
}
