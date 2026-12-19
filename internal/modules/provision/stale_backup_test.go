package provision

import (
	"context"
	"testing"
)

// A backup an earlier uninstall left behind is from before the first install: it must not survive a new one, or the next
// uninstall would restore it over everything changed since.
func TestSetupHubRefreshesALeftoverBackup(t *testing.T) {
	onlyWindows(t)
	f := &fakeSystem{files: map[string]string{`C:\ProgramData\ssh\sshd_config`: stockSSHD,
		`C:\ProgramData\ssh\sshd_config.gitsi.bak`: "PasswordAuthentication yes\n"}, adminResp: "True\r\n"}
	if err := SetupHub(context.Background(), f, opts()); err != nil {
		t.Fatal(err)
	}
	if got := f.files[`C:\ProgramData\ssh\sshd_config.gitsi.bak`]; got != stockSSHD {
		t.Fatalf("%q", got)
	}
	// while the configuration holds gitsi's block, the backup is the original and stays
	if err := SetupHub(context.Background(), f, opts()); err != nil {
		t.Fatal(err)
	}
	if got := f.files[`C:\ProgramData\ssh\sshd_config.gitsi.bak`]; got != stockSSHD {
		t.Fatalf("%q", got)
	}
}
