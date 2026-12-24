package provision

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// The hub's host key fingerprint lets the edge know it talks to the hub and not to another machine. Without it, ssh accepts the
// first key it sees (trust on first use). With `setup edge -hostkey SHA256:...` the fingerprint `setup hub` printed is compared
// and pinned.

// Fingerprint computes the SHA256 fingerprint of an OpenSSH public key, like `ssh-keygen -lf`. It accepts "type base64 [comment]"
// and the known_hosts/ssh-keyscan format "host type base64".
func Fingerprint(keyLine string) (string, error) {
	f := strings.Fields(keyLine)
	err := fmt.Errorf("no OpenSSH public key recognized in %.40q", keyLine)
	for i, w := range f {
		if (strings.HasPrefix(w, "ssh-") || strings.HasPrefix(w, "ecdsa-") || strings.HasPrefix(w, "sk-")) && i+1 < len(f) {
			blob, derr := base64.StdEncoding.DecodeString(f[i+1])
			if derr != nil { // not a key, or a host whose name starts like a type (ssh-hub): the key may come next
				err = fmt.Errorf("invalid public key: %w", derr)
				continue
			}
			sum := sha256.Sum256(blob)
			return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
		}
	}
	return "", err
}

// NormalizeFingerprint accepts the fingerprint with or without the "SHA256:" prefix and returns it with the prefix.
func NormalizeFingerprint(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.HasPrefix(strings.ToUpper(s), "SHA256:") {
		return "SHA256:" + s
	}
	if strings.HasPrefix(strings.ToUpper(s), "SHA256:") {
		return "SHA256:" + s[len("SHA256:"):]
	}
	return s
}

// ErrUnreadableKey marks a hub whose host key could not be read: it did not answer, or answered without a key.
var ErrUnreadableKey = errors.New("the hub's host key could not be read")

// Scanner gets the public key a hub presents (ssh-keyscan). It is injected to test without a network.
type Scanner func(ctx context.Context, host string, port int) (string, error)

var runKeyscan = func(ctx context.Context, args ...string) ([]byte, error) {
	return procx.Background(exec.CommandContext(ctx, "ssh-keyscan", args...)).Output()
}

// SystemScanner uses the system's ssh-keyscan, without authentication and with a deadline.
func SystemScanner(ctx context.Context, host string, port int) (string, error) {
	args := []string{"-t", "ed25519", "-T", "3"} // the Windows one always waits all of it, even with the key in hand
	if port != 0 {
		args = append(args, "-p", strconv.Itoa(port))
	}
	args = append(args, host)
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	scan := exec.CommandContext(cctx, "ssh-keyscan", args...)
	if scan.Err != nil {
		return "", fmt.Errorf("OpenSSH ssh-keyscan is required on the edge: %w", scan.Err)
	}
	out, err := runKeyscan(cctx, args...) // stdout: the key; stderr: comments
	// Win32-OpenSSH #2140: some versions advertise a KEX they cannot use.
	// Git for Windows ships another OpenSSH. Keep the same timeout, key type and pin check.
	if runtime.GOOS == "windows" && len(out) == 0 && unsupportedKEX(err) {
		base := os.Getenv("ProgramFiles")
		alt := filepath.Join(base, "Git", "usr", "bin", "ssh-keyscan.exe")
		if !filepath.IsAbs(base) {
			return "", fmt.Errorf("windows ssh-keyscan cannot negotiate with this hub: %w", err)
		}
		kex := err
		out, err = procx.Background(exec.CommandContext(cctx, alt, args...)).Output()
		if err != nil && len(out) == 0 {
			return "", fmt.Errorf("windows ssh-keyscan could not negotiate with the hub and git for windows ssh-keyscan failed: %w", errors.Join(kex, err))
		}
	}
	if err != nil && len(out) == 0 {
		return "", fmt.Errorf("ssh-keyscan: %w%s", err, keyscanStderr(err))
	}
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			return l, nil
		}
	}
	return "", fmt.Errorf("the hub presented no ed25519 key (is sshd running on %s:%d?)", host, portOr22(port))
}

// keyscanStderr is what ssh-keyscan said on failing ("Connection refused", "timed out"...), cleaned for one line.
func keyscanStderr(err error) string {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return ""
	}
	var lines []string
	for _, l := range strings.Split(string(exit.Stderr), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return ": " + strings.Map(func(r rune) rune { // it comes from outside and ends up on the terminal
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.Join(lines, "; "))
}

func unsupportedKEX(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "choose_kex: unsupported KEX method")
}

func portOr22(p int) int {
	if p == 0 {
		return 22
	}
	return p
}

// HostKeyResult describes what happened when checking the fingerprint.
type HostKeyResult struct {
	Fingerprint string // the one the hub presents
	Pinned      bool   // verified against the expected one and pinned in known_hosts
}

// VerifyHostKey gets the key the hub presents and, when an expected fingerprint was given, compares it and pins it in
// known_hosts. Without an expected fingerprint it changes nothing: it only returns the fingerprint for the user to compare.
func VerifyHostKey(ctx context.Context, scan Scanner, host string, port int, expected, knownHosts string) (HostKeyResult, error) {
	line, err := scan(ctx, host, port)
	if err != nil {
		return HostKeyResult{}, fmt.Errorf("%w: %w", ErrUnreadableKey, err)
	}
	fp, err := Fingerprint(line)
	if err != nil {
		return HostKeyResult{}, err
	}
	res := HostKeyResult{Fingerprint: fp}
	if expected == "" {
		return res, nil
	}
	if want := NormalizeFingerprint(expected); want != fp {
		return res, fault.New(fault.HostKey,
			fmt.Sprintf("the host key %s presents (%s) does not match the expected one (%s)", host, fp, want),
			"stop: it may not be your hub. If you reinstalled it, copy the new fingerprint from 'gitsi setup hub' on the hub")
	}
	if err := PinKnownHosts(knownHosts, line); err != nil {
		return res, err
	}
	res.Pinned = true
	return res, nil
}

// PinKnownHosts adds the key to known_hosts when it was not there. When there is ANOTHER key of the same type for that host, it
// fails: a fingerprint the user already accepted is never overwritten.
func PinKnownHosts(path, line string) error {
	f := strings.Fields(line)
	if len(f) < 3 {
		return fmt.Errorf("invalid key line: %.40q", line)
	}
	host, typ, blob := f[0], f[1], f[2]
	var existing string
	b, err := readOwn(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s, which gitsi does not rewrite without reading it: %w", path, err)
	}
	if err == nil {
		existing = string(b)
		for _, l := range strings.Split(strings.ReplaceAll(existing, "\r", ""), "\n") {
			lf := strings.Fields(l)
			if len(lf) >= 3 && slices.Contains(strings.Split(lf[0], ","), host) && lf[1] == typ {
				if lf[2] == blob {
					return nil // already there
				}
				return fault.New(fault.HostKey, "known_hosts already has another "+typ+" key for "+host,
					"if the hub was reinstalled: ssh-keygen -R "+host+" and repeat the command; otherwise, stop")
			}
		}
	}
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	return fsx.WriteFileAtomic(path, []byte(existing+line+"\n"), 0o600)
}

// hubHostFingerprint reads the hub's host key (ed25519) and returns its fingerprint; the hub shows it at the end of `setup hub`.
func hubHostFingerprint(sys System, programData string) (string, error) {
	b, err := sys.ReadFile(filepath.Join(programData, "ssh", "ssh_host_ed25519_key.pub"))
	if err != nil {
		return "", err
	}
	return Fingerprint(string(b))
}

// hubAddresses are this hub's addresses of the family of edge, an address or range: the firewall admits only that one. The
// temporary IPv6 addresses (a random suffix) change every day, so they are left out.
func hubAddresses(ctx context.Context, sys System, edge string) []string {
	family := "IPv4"
	if strings.Contains(edge, ":") {
		family = "IPv6"
	}
	out, _ := sys.PowerShell(ctx, `Get-NetIPAddress -AddressFamily `+family+` | Where-Object { $_.IPAddress -notmatch '^(127\.|169\.254\.|::1$|fe80:)' -and $_.SuffixOrigin -ne 'Random' } | ForEach-Object { $_.IPAddress }`)
	return strings.Fields(out)
}

// pickIP picks the hub IP on the same network as the edge (a /24, or a /64 in IPv6); otherwise, the first one.
func pickIP(ips []string, edgeIP string) string {
	if len(ips) == 0 {
		return "<hub-ip>"
	}
	edgeIP, _, _ = strings.Cut(edgeIP, "/")
	edge, _ := netip.ParseAddr(edgeIP)
	bits := 24
	if edge.Is6() {
		bits = 64
	}
	network, _ := edge.Prefix(bits)
	for _, ip := range ips {
		if a, err := netip.ParseAddr(ip); err == nil && network.Contains(a) {
			return ip
		}
	}
	return ips[0]
}

// pairingGuidance is what `setup hub` prints at the end: the edge's exact command, with the fingerprint to verify and pin it.
func pairingGuidance(fingerprint, hubIP, user string, port int) string {
	nl := string(rune(10))
	cmd := "  " + pairAgain(config.Hub{Host: hubIP, User: user, Port: port})
	if fingerprint == "" {
		return nl + "On the edge, run:" + nl + cmd + nl
	}
	if port != 22 { // the edge may be trying another one
		return nl + "This hub's fingerprint: " + fingerprint + nl + nl +
			fmt.Sprintf("This hub uses port %d. A 'gitsi setup edge' that waits on the edge finishes on its own only if it was given that -port.", port) + nl +
			"Otherwise, stop it and run there (with its -key, -alias, -tunnel and -tunnel-command, if it used them):" + nl + cmd + " -hostkey " + fingerprint + nl
	}
	return nl + "This hub's fingerprint: " + fingerprint + nl + nl +
		"If 'gitsi setup edge' is waiting on the edge, it finishes on its own: check that it shows this fingerprint." + nl +
		"Otherwise, on the edge, run (with its -key, -alias, -tunnel and -tunnel-command, if it used them):" + nl + cmd + " -hostkey " + fingerprint + nl
}

// EnsureHubDirs creates gitsi's folders on the hub (repos, mailbox, jobs) when missing.
func EnsureHubDirs(lay layout.Layout) error {
	for _, d := range []string{lay.Home, lay.Repos, lay.Mailbox, lay.Jobs} {
		if err := os.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// printLayout shows the hub's layout, one path per line.
func printLayout(w io.Writer, l layout.Layout) {
	fmt.Fprintln(w, "  repos:    "+l.Repos)
	fmt.Fprintln(w, "  mailbox:  "+l.Mailbox)
	fmt.Fprintln(w, "  gitsi:    "+l.Binary)
}
