package shellcmd

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetOEMCP            = kernel32.NewProc("GetOEMCP")
	procMultiByteToWideChar = kernel32.NewProc("MultiByteToWideChar")
)

// cmdCommand hands the script to cmd.exe as written: Go's argument quoting is not the one cmd reads. The exit code comes out on its
// own; adding `exit /b %ERRORLEVEL%` would break it, because cmd expands the variable before it runs the line.
func cmdCommand(script string) (*exec.Cmd, error) {
	script = strings.TrimRight(script, "\r\n")
	if strings.ContainsAny(script, "\r\n") {
		return nil, errors.New("cmd runs a single line and would ignore the rest: join the commands with && or &, or use powershell")
	}
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + script + `"`}
	return cmd, nil
}

// posixCommand quotes the script for the MSYS runtime of Git's shells, which reads every double backslash as one, where Windows
// programs (and Go's quoting) do so only before a quote.
func posixCommand(path, script string) *exec.Cmd {
	cmd := exec.Command(path)
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + path + `" -c "` + quoted + `"`}
	return cmd
}

// fromOEM converts from the code page console programs use by default. On a failure it returns p as it is.
func fromOEM(p []byte) []byte {
	cp, _, _ := procGetOEMCP.Call()
	n, _, _ := procMultiByteToWideChar.Call(cp, 0, uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)), 0, 0)
	if n == 0 {
		return p
	}
	wide := make([]uint16, n)
	n, _, _ = procMultiByteToWideChar.Call(cp, 0, uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)), uintptr(unsafe.Pointer(&wide[0])), n)
	return []byte(string(utf16.Decode(wide[:n])))
}
