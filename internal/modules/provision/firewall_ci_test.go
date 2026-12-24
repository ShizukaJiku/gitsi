package provision

import (
	"context"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// The firewall itself: only on the CI's disposable Windows, since it changes the rule a real hub uses.
func TestTheFirewallRuleIsChangedInPlace(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("only on the CI's Windows")
	}
	if !IsAdmin() {
		t.Fatal("the CI's Windows runs as administrator: skipping this would go unnoticed")
	}
	sys := realSystem{out: io.Discard}
	run := func(script string) string {
		t.Helper()
		out, err := sys.PowerShell(t.Context(), script)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	t.Cleanup(func() { _, _ = sys.PowerShell(context.Background(), admitScript(22, nil)) })
	run("New-NetFirewallRule -Name 'OpenSSH-Server-In-TCP-own' -DisplayName own -Direction Inbound -Protocol TCP -LocalPort 2200 -Action Allow | Out-Null")
	t.Cleanup(func() {
		_, _ = sys.PowerShell(context.Background(), "Remove-NetFirewallRule -Name 'OpenSSH-Server-In-TCP-own'")
	})
	run("New-NetFirewallRule -Name 'gitsi-ssh-own' -DisplayName own -Direction Inbound -Protocol TCP -LocalPort 2201 -RemoteAddress 203.0.113.9 -Action Allow | Out-Null")
	t.Cleanup(func() {
		_, _ = sys.PowerShell(context.Background(), "Remove-NetFirewallRule -Name 'gitsi-ssh-own'")
	})
	for _, c := range []struct {
		port      string
		n         int
		addresses []string
	}{{"22", 22, []string{"192.0.2.7"}}, {"2222", 2222, []string{"192.0.2.7", "198.51.100.0/24"}}} {
		run(admitScript(c.n, c.addresses))
		got, err := admittedAddresses(t.Context(), sys)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, c.addresses) {
			t.Fatal(got, err)
		}
		if port := run(winps.SSHRulePort); port != c.port {
			t.Fatal(port)
		}
	}
	run(admitScript(22, nil))
	if got, err := admittedAddresses(t.Context(), sys); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	run("$ErrorActionPreference = 'Stop'; Get-NetFirewallRule -Name 'OpenSSH-Server-In-TCP-own','gitsi-ssh-own' | Out-Null") // another's rule stays
}
