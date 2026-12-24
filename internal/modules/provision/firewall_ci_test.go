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
	if runtime.GOOS != "windows" || os.Getenv("GITHUB_ACTIONS") != "true" || !IsAdmin() {
		t.Skip("only on the CI's Windows")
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
}
