package provision

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// tunnelScanner returns the Scanner that reads the hub's key through its tunnel; a variable for tests.
var tunnelScanner = TunnelScanner

// TunnelScanner reads the key a hub presents through a tunnel (D48). ssh-keyscan has no ProxyCommand, so ssh itself connects
// through the tunnel, without logging in (no authentication method), and records the key under the hub's name in a throwaway
// known_hosts: the user's own is not touched, and the caller pins the key only once it matches the expected fingerprint.
func TunnelScanner(tunnelHost, command, user string) Scanner {
	return func(ctx context.Context, host string, port int) (string, error) {
		dir, err := os.MkdirTemp("", "gitsi-hostkey-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		known := filepath.Join(dir, "known_hosts")
		name := transport.HostKeyName(host, port)
		args := tunnelScanArgs(known, name, command, user+"@"+tunnelHost, port)
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := procx.Background(exec.CommandContext(cctx, "ssh", args...)).CombinedOutput() // it always fails: nothing logs in
		if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
			return "", fmt.Errorf("ssh could not be run: %w", err)
		}
		b, _ := os.ReadFile(known)
		for l := range strings.Lines(string(b)) {
			if f := strings.Fields(l); len(f) >= 3 && f[0] == name && f[1] == "ssh-ed25519" {
				return name + " " + f[1] + " " + f[2], nil
			}
		}
		return "", fmt.Errorf("the hub presented no ed25519 key through the tunnel %s: %s", tunnelHost, lastLine(string(out)))
	}
}

// tunnelScanArgs are ssh's arguments to read the key name presents through the tunnel into known, without logging in.
func tunnelScanArgs(known, name, command, target string, port int) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "IgnoreUnknown=WarnWeakCrypto,UseKeychain", // ~/.ssh/config may have them, and an older ssh would not start
		"-o", "StrictHostKeyChecking=accept-new",
		// quoted: the value is a list of files separated by spaces, and the temporary folder can have one (C:\Users\Jane Doe)
		"-o", "UserKnownHostsFile=" + transport.QuoteOption(filepath.ToSlash(known)),
		"-o", "HashKnownHosts=no",
		"-o", "HostKeyAlias=" + name,
		"-o", "HostKeyAlgorithms=ssh-ed25519", // the key 'gitsi setup hub' shows the fingerprint of
		"-o", "PreferredAuthentications=none", // the key is recorded before authentication: nothing logs in
		"-o", "ConnectTimeout=" + strconv.Itoa(int(transport.ConnectTimeout/time.Second)),
		"-o", "ProxyCommand=" + command,
	}
	if port != 0 {
		args = append(args, "-p", strconv.Itoa(port))
	}
	return append(args, "--", target, "exit")
}

// lastLine is the last non-empty line of a program's output, where ssh explains a failure.
func lastLine(s string) string {
	last := "no output"
	for l := range strings.Lines(strings.ReplaceAll(s, "\r", "")) {
		if l = strings.TrimSpace(l); l != "" {
			last = l
		}
	}
	return last
}
