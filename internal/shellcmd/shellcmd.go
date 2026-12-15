// Package shellcmd runs a script in the shell it was written for, so that its exit code and its text come out the same whatever the
// shell: each one reports failures and encodes its output in its own way.
package shellcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// Shells are the names Command accepts.
var Shells = []string{"powershell", "cmd", "bash", "sh"}

// Command returns the process that runs script in shell. Its output goes through a Decoder.
func Command(shell, script string) (*exec.Cmd, error) {
	if strings.TrimSpace(script) == "" {
		return nil, errors.New("the script is empty")
	}
	if strings.ContainsRune(script, 0) {
		return nil, errors.New("the script has a NUL character")
	}
	switch shell {
	case "powershell":
		if runtime.GOOS != "windows" {
			return nil, errors.New("powershell is only available on Windows")
		}
		// -Command and not -EncodedCommand, which turns stderr into CLIXML. The last line keeps the exit code of a native program
		// ($LASTEXITCODE) or of a cmdlet that failed ($?); on a line of its own, a script that ends in a comment does not swallow it.
		return winps.Command(context.Background(), "-NoProfile", "-NonInteractive", "-Command",
			"$ProgressPreference = 'SilentlyContinue'; [Console]::OutputEncoding = [Text.Encoding]::UTF8\n"+script+
				"\nif ($LASTEXITCODE) { exit $LASTEXITCODE } elseif (-not $?) { exit 1 }"), nil
	case "cmd":
		return cmdCommand(script)
	case "bash", "sh":
		path, err := findPosix(shell)
		if err != nil {
			return nil, err
		}
		return posixCommand(path, script), nil
	}
	return nil, fmt.Errorf("unknown shell %q: use %s", shell, strings.Join(Shells, ", "))
}

// findPosix finds bash or sh. On Windows, the bash.exe of System32 and WindowsApps is WSL: another system, with other files and
// programs, so it is never chosen; Git for Windows brings both shells even when only git is on the PATH.
func findPosix(name string) (string, error) {
	if runtime.GOOS != "windows" {
		return exec.LookPath(name)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		lower := strings.ToLower(filepath.Clean(dir))
		if dir == "" || !filepath.IsAbs(dir) || strings.HasSuffix(lower, `\system32`) || strings.HasSuffix(lower, `\windowsapps`) {
			continue
		}
		if path := filepath.Join(dir, name+".exe"); isFile(path) {
			return path, nil
		}
	}
	if git, err := exec.LookPath("git"); err == nil {
		for _, up := range []string{"..", filepath.Join("..", "..")} { // Git\cmd\git.exe, Git\mingw64\bin\git.exe
			if path := filepath.Join(filepath.Dir(git), up, "bin", name+".exe"); isFile(path) {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("%s was not found: install Git for Windows, which includes it, or use powershell or cmd", name)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
