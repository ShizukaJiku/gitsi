package provision

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

type failingHubSystem struct {
	*fakeSystem
	shellFailure string
	readFailure  string
	writeFailure string
	cause        error
	configWrites int
	failRestore  bool
	failStart    bool
}

func (f failingHubSystem) PowerShell(ctx context.Context, script string) (string, error) {
	if f.failStart && strings.TrimSpace(script) == "Start-Service sshd" {
		return "", f.cause
	}
	if f.shellFailure != "" && strings.Contains(script, f.shellFailure) {
		return "", f.cause
	}
	return f.fakeSystem.PowerShell(ctx, script)
}

func (f failingHubSystem) ReadFile(path string) ([]byte, error) {
	if path == f.readFailure {
		return nil, f.cause
	}
	return f.fakeSystem.ReadFile(path)
}

func (f *failingHubSystem) WriteFile(path string, data []byte) error {
	if f.failRestore && strings.HasSuffix(path, "sshd_config") {
		f.configWrites++
		if f.configWrites == 2 {
			return f.cause
		}
	}
	if path == f.writeFailure {
		return f.cause
	}
	return f.fakeSystem.WriteFile(path, data)
}

func TestSetupHubJoinsSSHDAndRestoreFailures(t *testing.T) {
	options := opts()
	options.ProgramData = t.TempDir()
	configPath := filepath.Join(options.ProgramData, "ssh", "sshd_config")
	cause := errors.New("fixture restore failure")
	sys := &failingHubSystem{
		fakeSystem: &fakeSystem{files: map[string]string{configPath: stockSSHD}, sshdErr: errors.New("invalid config")},
		cause:      cause, failRestore: true,
	}
	err := SetupHub(t.Context(), sys, options)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "invalid sshd_config") || !strings.Contains(err.Error(), "restore previous sshd_config") {
		t.Fatalf("SetupHub error = %v, want joined validation and restore errors", err)
	}
}

func TestSetupHubReportsServiceStartFailure(t *testing.T) {
	options := opts()
	options.ProgramData = t.TempDir()
	cause := errors.New("service start failed")
	sys := &failingHubSystem{
		fakeSystem: &fakeSystem{files: map[string]string{filepath.Join(options.ProgramData, "ssh", "sshd_config"): stockSSHD}},
		cause:      cause, failStart: true,
	}
	if err := SetupHub(t.Context(), sys, options); !errors.Is(err, cause) {
		t.Fatalf("SetupHub error = %v, want start failure", err)
	}
}

func TestSetupHubStopsBeforeStartingSSHDWhenProvisioningFails(t *testing.T) {
	options := opts()
	options.ProgramData = t.TempDir()
	options.UserProfile = t.TempDir()
	configPath := filepath.Join(options.ProgramData, "ssh", "sshd_config")
	backup := configPath + ".gitsi.bak"
	keys := filepath.Join(options.UserProfile, ".ssh", "authorized_keys")
	cause := errors.New("fixture I/O failure")
	for _, tc := range []struct {
		name, shell, read, write string
		want                     string
		originalConfig           bool
	}{
		{name: "OpenSSH installation", shell: "Get-WindowsCapability", want: "installing OpenSSH Server", originalConfig: true},
		{name: "configuration read", read: configPath, want: "could not read", originalConfig: true},
		{name: "backup read", read: backup, want: "could not verify", originalConfig: true},
		{name: "backup write", write: backup, want: "fixture I/O failure", originalConfig: true},
		{name: "configuration write", write: configPath, want: "fixture I/O failure", originalConfig: true},
		{name: "group lookup", shell: "Get-LocalGroupMember", want: "Administrators group"},
		{name: "existing keys read", read: keys, want: "existing authorized keys"},
		{name: "keys write", write: keys, want: "fixture I/O failure"},
		{name: "firewall", shell: "New-NetFirewallRule", want: "fixture I/O failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := &failingHubSystem{
				fakeSystem:   &fakeSystem{files: map[string]string{configPath: stockSSHD}},
				shellFailure: tc.shell, readFailure: tc.read, writeFailure: tc.write, cause: cause,
			}
			err := SetupHub(t.Context(), sys, options)
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("SetupHub returned %v, want %q wrapping the fixture error", err, tc.want)
			}
			for _, script := range sys.scripts {
				if strings.TrimSpace(script) == "Start-Service sshd" || strings.Contains(script, "Automatic") {
					t.Fatal("sshd started, or would with Windows, after an incomplete setup")
				}
			}
			if tc.originalConfig && sys.files[configPath] != stockSSHD {
				t.Fatal("failed provisioning replaced the original configuration")
			}
		})
	}
}

// A restart that fails (the new port is taken, say) must not leave a working hub without sshd, nor its firewall on the new port.
func TestSetupHubRestoresARunningHubWhenTheRestartFails(t *testing.T) {
	options := opts()
	options.ProgramData, options.UserProfile = t.TempDir(), t.TempDir()
	configPath := filepath.Join(options.ProgramData, "ssh", "sshd_config")
	firewall := &firewallSystem{fakeSystem: fakeSystem{files: map[string]string{configPath: stockSSHD}, adminResp: "False"}}
	if err := SetupHub(t.Context(), firewall, options); err != nil {
		t.Fatal(err)
	}
	before := firewall.files[configPath]
	firewall.running, firewall.scripts = true, nil
	cause := errors.New("the port is taken")
	options.Port = 2222
	err := SetupHub(t.Context(), restartFails{firewall, cause}, options)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "running again") {
		t.Fatalf("SetupHub error = %v", err)
	}
	if firewall.files[configPath] != before {
		t.Error("the configuration that does not start stayed")
	}
	n := len(firewall.scripts)
	if n == 0 || firewall.scripts[n-1] != "Restart-Service sshd -Force" {
		t.Fatalf("sshd was not started again: %q", firewall.scripts)
	}
	var last string
	for _, s := range firewall.scripts {
		if strings.Contains(s, "New-NetFirewallRule") {
			last = s
		}
	}
	if !strings.Contains(last, "-LocalPort 22 ") {
		t.Errorf("the firewall does not admit the port sshd uses again: %s", last)
	}
}

type restartFails struct {
	*firewallSystem
	cause error
}

func (r restartFails) PowerShell(ctx context.Context, script string) (string, error) {
	if script == "Restart-Service sshd" {
		return "", r.cause
	}
	return r.firewallSystem.PowerShell(ctx, script)
}

// sshd refuses the new configuration and goes on with the previous one: the firewall must admit the edges on its port again.
func TestSetupHubRestoresTheFirewallPortWhenSSHDRefusesTheConfiguration(t *testing.T) {
	for _, failRule := range []bool{false, true} {
		options := opts()
		options.ProgramData, options.UserProfile = t.TempDir(), t.TempDir()
		firewall := &firewallSystem{fakeSystem: fakeSystem{adminResp: "False",
			files: map[string]string{filepath.Join(options.ProgramData, "ssh", "sshd_config"): stockSSHD}}}
		if err := SetupHub(t.Context(), firewall, options); err != nil {
			t.Fatal(err)
		}
		cause := errors.New("the rule cannot be written")
		firewall.running, firewall.scripts, firewall.sshdErr = true, nil, errors.New("bad configuration")
		options.Port = 2222
		var sys System = firewall
		if failRule {
			sys = oldPortFails{firewall, cause}
		}
		err := SetupHub(t.Context(), sys, options)
		if err == nil || !strings.Contains(err.Error(), "invalid sshd_config") || errors.Is(err, cause) != failRule {
			t.Fatalf("SetupHub error = %v", err)
		}
		if last := firewall.scripts[len(firewall.scripts)-1]; !failRule && !strings.Contains(last, "-LocalPort 22 ") {
			t.Errorf("the firewall does not admit the port sshd keeps: %s", last)
		}
	}
}

type oldPortFails struct {
	*firewallSystem
	cause error
}

func (o oldPortFails) PowerShell(ctx context.Context, script string) (string, error) {
	if strings.Contains(script, "-LocalPort 22 ") {
		return "", o.cause
	}
	return o.firewallSystem.PowerShell(ctx, script)
}
