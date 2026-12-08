package dockercli

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// Runs the real script over a temporary registry key.
func TestRemovePathScriptDropsOnlyThatFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires the Windows registry")
	}
	key := fmt.Sprintf(`HKCU:\Software\gitsi-test-path-%d`, os.Getpid())
	ps := func(script string) string {
		out, err := winps.Command(context.Background(), "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	ps(`New-Item -Path '` + key + `' -Force | Out-Null; Set-ItemProperty -LiteralPath '` + key + `' -Name Path -Type ExpandString -Value '%SystemRoot%\a;C:\gitsi\;C:\gitsi\sub'`)
	defer ps(`Remove-Item -LiteralPath '` + key + `' -Recurse -Force`)

	ps(RemovePathScript(key, `C:\gitsi`))
	got := ps(`(Get-Item -LiteralPath '` + key + `').GetValue('Path', '', 'DoNotExpandEnvironmentNames')`)
	if got != `%SystemRoot%\a;C:\gitsi\sub` {
		t.Fatalf("%q", got)
	}
}
