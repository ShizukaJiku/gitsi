package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// System abstracts what setup hub does to the machine, to test it and to offer -dry-run.
type System interface {
	PowerShell(ctx context.Context, script string) (string, error)
	Run(ctx context.Context, name string, args ...string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Logf(format string, a ...any)
}

type realSystem struct{ out io.Writer }

func (s realSystem) PowerShell(ctx context.Context, script string) (string, error) {
	return s.Run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

func (s realSystem) Run(ctx context.Context, name string, args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = winps.Env(os.Environ()) // setup hub runs powershell.exe, often from a PowerShell 7 console
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := procx.Background(cmd).Run()
	if err != nil {
		return buf.String(), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(buf.String()))
	}
	return buf.String(), nil
}

func (s realSystem) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

func (s realSystem) WriteFile(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(p, data, 0o644) // whole or not at all: sshd must never read half a configuration or key list
}

func (s realSystem) Logf(f string, a ...any) { fmt.Fprintf(s.out, f+"\n", a...) }

// dryRun reads real files but neither writes nor runs anything: it only shows what it would do.
type dryRun struct {
	realSystem
	sshdConfig  string // sshd_config: when it does not exist yet (OpenSSH Server not installed), it reads instead...
	sshdDefault string // ...sshd_config_default, the one OpenSSH copies when sshd starts for the first time
}

// defaultSSHDConfig is the effective content of Win32-OpenSSH's sshd_config_default, for when not even that file exists yet.
const defaultSSHDConfig = `AuthorizedKeysFile	.ssh/authorized_keys
Subsystem	sftp	sftp-server.exe
Match Group administrators
       AuthorizedKeysFile __PROGRAMDATA__/ssh/administrators_authorized_keys
`

// ReadFile: in real mode step 1 installs OpenSSH Server and starts sshd, which creates sshd_config. In -dry-run that step does not
// run, so on a machine without OpenSSH Server the file does not exist: the plan is computed on the one that would be created.
func (d dryRun) ReadFile(p string) ([]byte, error) {
	b, err := d.realSystem.ReadFile(p)
	if err == nil || d.sshdConfig == "" || p != d.sshdConfig || !errors.Is(err, fs.ErrNotExist) {
		return b, err
	}
	if b, derr := d.realSystem.ReadFile(d.sshdDefault); derr == nil {
		fmt.Fprintf(d.out, "  [dry-run] %s does not exist yet (OpenSSH Server not installed): the plan starts from %s\n", p, d.sshdDefault)
		return b, nil
	}
	fmt.Fprintf(d.out, "  [dry-run] %s does not exist yet (OpenSSH Server not installed): the plan starts from OpenSSH's factory configuration\n", p)
	return []byte(defaultSSHDConfig), nil
}

func (d dryRun) PowerShell(ctx context.Context, script string) (string, error) {
	if script == winps.SSHRuleAddresses { // it only reads, and the plan must show the edges that stay
		out, err := d.realSystem.PowerShell(ctx, script)
		if err != nil {
			fmt.Fprintln(d.out, "  [dry-run] could not read which machines the firewall already admits; the real run needs it")
		}
		return out, nil
	}
	fmt.Fprintf(d.out, "  [dry-run] PowerShell:\n    %s\n", strings.ReplaceAll(script, "\n", "\n    "))
	return "", nil
}

func (d dryRun) Run(_ context.Context, name string, args ...string) (string, error) {
	fmt.Fprintf(d.out, "  [dry-run] run: %s %s\n", name, strings.Join(args, " "))
	return "", nil
}

func (d dryRun) WriteFile(p string, data []byte) error {
	fmt.Fprintf(d.out, "  [dry-run] write %s (%d bytes)\n", p, len(data))
	return nil
}
