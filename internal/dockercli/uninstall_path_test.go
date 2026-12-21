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

// PowerShell ends a '...' string at a typographic quote too: a profile folder such as O'Brien, with either apostrophe.
func TestPathScriptsWithQuotesInTheFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires the Windows registry")
	}
	key := fmt.Sprintf(`HKCU:\Software\gitsi-test-quotes-%d`, os.Getpid())
	run := func(script string) string {
		out, err := winps.Command(context.Background(), "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
		if err != nil {
			t.Errorf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	defer run(`Remove-Item -LiteralPath '` + key + `' -Recurse -Force -ErrorAction SilentlyContinue`)
	for _, dir := range []string{`C:\Users\O'Brien\docker-cli`, "C:\\Users\\O\u2019Brien\\docker-cli"} {
		if got := run(UserPathScript(key, dir)); got != "ADDED" {
			t.Errorf("%s: %q", dir, got)
		}
		if got := run(UserPathScript(key, dir)); got != "PRESENT" {
			t.Errorf("%s again: %q", dir, got)
		}
		run(RemovePathScript(key, dir))
		if got := run(`(Get-Item -LiteralPath '` + key + `').GetValue('Path', '', 'DoNotExpandEnvironmentNames')`); got != "" {
			t.Errorf("%s was not removed: %q", dir, got)
		}
	}
}
