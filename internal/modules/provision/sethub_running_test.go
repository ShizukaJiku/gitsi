package provision

import (
	"context"
	"strings"
	"testing"
)

// serviceScripts are the scripts that stop or restart a running sshd, which cut every session the other edges hold. The
// installation script stops only an sshd that was not running (fresh, with the stock configuration).
func serviceScripts(f *fakeSystem) []string {
	var out []string
	for _, s := range f.scripts {
		if strings.Contains(s, "Get-WindowsCapability") {
			if !strings.Contains(s, "if ((Get-Service sshd).Status -eq 'Running') { 'running' } else {") {
				out = append(out, s) // it would stop a running one
			}
			continue
		}
		if strings.Contains(s, "Stop-Service sshd") || strings.Contains(s, "Restart-Service sshd") {
			out = append(out, s)
		}
	}
	return out
}

// Admitting one more edge on a hub that works changes neither sshd_config nor its service: the sessions of the other edges
// (watch, tunnels, agent sessions) go on (#44).
func TestSetupHubAdmitsAnotherEdgeWithoutRestartingSSHD(t *testing.T) {
	onlyWindows(t)
	f := &fakeSystem{files: map[string]string{`C:\ProgramData\ssh\sshd_config`: stockSSHD}, adminResp: "False"}
	if err := SetupHub(context.Background(), f, opts()); err != nil {
		t.Fatal(err)
	}
	f.scripts, f.runs, f.running = nil, nil, true
	o := opts()
	o.EdgeIP, o.PublicKey = "192.0.2.8", "ssh-ed25519 AAAAC3Nzother second"
	if err := SetupHub(context.Background(), f, o); err != nil {
		t.Fatal(err)
	}
	if got := serviceScripts(f); len(got) != 0 {
		t.Fatalf("sshd must not be stopped or restarted when its configuration did not change:\n%s", strings.Join(got, "\n---\n"))
	}
	if !strings.Contains(f.files[`C:\Users\user\.ssh\authorized_keys`], "second") {
		t.Fatal("the second key was not admitted")
	}
}

// When sshd_config changes on a hub that works, sshd is restarted at the end, never stopped while the rest is done.
func TestSetupHubRestartsSSHDOnlyAtTheEndWhenItsConfigurationChanged(t *testing.T) {
	onlyWindows(t)
	f := &fakeSystem{files: map[string]string{`C:\ProgramData\ssh\sshd_config`: stockSSHD}, adminResp: "False", running: true}
	if err := SetupHub(context.Background(), f, opts()); err != nil {
		t.Fatal(err)
	}
	got := serviceScripts(f)
	// after it, only that it starts with Windows
	if len(got) != 1 || strings.TrimSpace(got[0]) != "Restart-Service sshd" || strings.TrimSpace(f.scripts[len(f.scripts)-2]) != "Restart-Service sshd" {
		t.Fatalf("%q", got)
	}
}

// A step that fails after sshd_config was rewritten puts the previous one back, and a running sshd is never left stopped.
func TestSetupHubFailureRestoresTheConfigurationAndKeepsSSHDRunning(t *testing.T) {
	onlyWindows(t)
	cfg := `C:\ProgramData\ssh\sshd_config`
	for _, sys := range []*failingSystem{{failPS: "DefaultShell"}, {failPS: "Get-LocalGroupMember"}, {failWrite: "authorized_keys"},
		{failRun: "icacls"}, {failPS: "New-NetFirewallRule"}, {failRun: "sshd.exe"}} {
		sys.fakeSystem = &fakeSystem{files: map[string]string{cfg: stockSSHD}, adminResp: "False", running: true}
		err := SetupHub(context.Background(), sys, opts())
		if err == nil {
			t.Fatalf("%+v: it must fail", sys)
		}
		if sys.files[cfg] != stockSSHD {
			t.Errorf("%v: the previous sshd_config must be back", err)
		}
		if got := serviceScripts(sys.fakeSystem); len(got) != 0 {
			t.Errorf("%v: a running sshd must not be stopped: %q", err, got)
		}
		if sys.failRun == "sshd.exe" && !strings.Contains(err.Error(), "keeps running") {
			t.Errorf("the message must say sshd keeps the configuration that worked: %v", err)
		}
	}
}

// The real writer replaces the file whole: an interruption cannot leave sshd_config or the keys half written.
func TestRealSystemWritesWhole(t *testing.T) {
	dir := t.TempDir()
	p := dir + `/ssh/sshd_config`
	sys := realSystem{}
	for _, content := range []string{"long first content\n", "short\n"} {
		if err := sys.WriteFile(p, []byte(content)); err != nil {
			t.Fatal(err)
		}
		if b, err := sys.ReadFile(p); err != nil || string(b) != content {
			t.Fatalf("%q %v", b, err)
		}
	}
}
