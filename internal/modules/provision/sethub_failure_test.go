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
}

func (f failingHubSystem) PowerShell(ctx context.Context, script string) (string, error) {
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

func (f failingHubSystem) WriteFile(path string, data []byte) error {
	if path == f.writeFailure {
		return f.cause
	}
	return f.fakeSystem.WriteFile(path, data)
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
			sys := failingHubSystem{
				fakeSystem:   &fakeSystem{files: map[string]string{configPath: stockSSHD}},
				shellFailure: tc.shell, readFailure: tc.read, writeFailure: tc.write, cause: cause,
			}
			err := SetupHub(t.Context(), sys, options)
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("SetupHub returned %v, want %q wrapping the fixture error", err, tc.want)
			}
			for _, script := range sys.scripts {
				if strings.TrimSpace(script) == "Start-Service sshd" {
					t.Fatal("sshd started after an incomplete setup")
				}
			}
			if tc.originalConfig && sys.files[configPath] != stockSSHD {
				t.Fatal("failed provisioning replaced the original configuration")
			}
		})
	}
}
