package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// SSHExec implements Transport by running the system's ssh.exe.
type SSHExec struct {
	Host    string
	User    string
	Port    int
	KeyFile string
	Binary  string // default "ssh"
	// SCPBinary is the scp used for downloads (default "scp"); configurable to test without a network.
	SCPBinary string
	// Trace, when not nil, receives one line per ssh/scp run (command and duration). gitsi -v turns it on.
	Trace func(line string)
	// OS is the hub's system (config hub.os; "" = not known, tried as Windows first).
	OS string
	// Locate, when not nil, says before each connection where the hub answers now, given the address used last, and whether it
	// answered there: when it did not and Proxy is set, the connection goes through the tunnel. It may change Proxy: it runs
	// with the lock held.
	Locate func(ctx context.Context, current string) (host string, direct bool)
	// Proxy, optional, is another way to the same hub: a tunnel (config hub.tunnel_host and hub.tunnel_command).
	Proxy *Proxy
	// Probe, optional, asks the hub's addresses again, ignoring what Locate remembers: Recheck uses it to leave the tunnel.
	Probe func(ctx context.Context, current string) (host string, direct bool)
	// Expire, optional, is called when a run through the tunnel could not reach the hub: the next connection asks the addresses
	// again instead of trusting what Locate remembers (the tunnel may be down while the hub's network answers).
	Expire func(current string)
	// Detour, optional, is called when a direct run of a hub with a tunnel met another key or no ssh at the hub's address: away
	// from home another machine may answer there, so the next connections take the tunnel.
	Detour func(current string)
	// KnownHosts, optional, is the known_hosts file ssh checks the hub's key in: the one gitsi reads to recognize the hub.
	// Windows' OpenSSH takes its default from the user's profile and ignores the environment, so the two could differ.
	KnownHosts string

	mu       sync.Mutex // guards Host, Proxy and tunneled once Locate may change them
	tunneled bool
}

// Proxy is a tunnel's host that reaches the hub and the command OpenSSH runs to get there (ProxyCommand).
type Proxy struct {
	Host    string
	Command string
}

// Settle returns the hub's address, its name for the host key, after choosing where the connections go now.
func (s *SSHExec) Settle(ctx context.Context) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Locate != nil {
		var direct bool
		s.Host, direct = s.Locate(ctx, s.Host)
		s.tunneled = !direct && s.Proxy != nil
	}
	return s.Host
}

// Recheck, while the connections go through the tunnel, asks whether the hub answers on its addresses again and, when it does,
// makes the next connections go there. It reports that change: a long session (watch) then reconnects to leave the tunnel.
// The probe runs without the lock, so connections opened meanwhile are not held up by it.
func (s *SSHExec) Recheck(ctx context.Context) bool {
	s.mu.Lock()
	if !s.tunneled || s.Probe == nil {
		s.mu.Unlock()
		return false
	}
	current := s.Host
	s.mu.Unlock()
	host, direct := s.Probe(ctx, current)
	if !direct {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Host, s.tunneled = host, false
	return true
}

// Tunneling says whether the connections go through the tunnel.
func (s *SSHExec) Tunneling() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tunneled
}

// way is the route one ssh run takes, read once: its options and its target must agree while another connection of the same
// transport changes the route (Settle, Recheck).
type way struct {
	host     string // where ssh connects: the hub's address, or the tunnel's host
	addr     string // the hub's address
	alias    string // the hub's name in known_hosts
	proxy    *Proxy // the tunnel configured then, used only when tunneled
	tunneled bool
}

func (s *SSHExec) way() way {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := way{host: s.Host, addr: s.Host, alias: HostKeyName(s.Host, s.Port), proxy: s.Proxy, tunneled: s.tunneled}
	if s.tunneled {
		w.host = w.proxy.Host
	}
	return w
}

// QuoteOption quotes an option's value with spaces: ssh splits a -o value on them, as it does a line of ssh_config.
func QuoteOption(v string) string {
	if strings.ContainsAny(v, " \t") {
		return `"` + v + `"`
	}
	return v
}

// HostKeyName is how known_hosts names the hub's key: its address, with the port when it is not 22.
func HostKeyName(host string, port int) string {
	if port == 0 || port == 22 {
		return host
	}
	return "[" + host + "]:" + strconv.Itoa(port)
}

var (
	_ Transport = (*SSHExec)(nil)
	_ Router    = (*SSHExec)(nil)
)

// RemoteOS is the hub's system (see OSOf).
func (s *SSHExec) RemoteOS() string { return s.OS }

func (s *SSHExec) binary() string {
	if s.Binary != "" {
		return s.Binary
	}
	return "ssh"
}

func openSSHCommand(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	if cmd.Err != nil {
		cmd.Err = fmt.Errorf("OpenSSH client is required on the edge (%s): %w", binary, cmd.Err)
	}
	return cmd
}

// options returns the common ssh options of w (without the target).
func (s *SSHExec) options(w way) []string {
	return s.commonOptions(w, "-p", "-o", "ForwardAgent=no", "-o", "ForwardX11=no")
}

// ConnectTimeout is ssh's and scp's deadline to reach the hub: a powered-off or unreachable hub fails in seconds instead of
// hanging the command. Whoever waits on a session (hubclient's greeting) must wait longer, so ssh reports the cause itself.
const ConnectTimeout = 10 * time.Second

// commonOptions is the base shared by ssh and scp: key only, no agent or X11. portFlag is -p (ssh) or -P (scp).
func (s *SSHExec) commonOptions(w way, portFlag string, extra ...string) []string {
	hostKey := "StrictHostKeyChecking=accept-new"
	if w.tunneled {
		// through a tunnel the hub must present the key already known for its address: anyone can stand behind a tunnel's name
		hostKey = "StrictHostKeyChecking=yes"
	}
	a := []string{
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", hostKey,
		"-o", "ConnectTimeout=" + strconv.Itoa(int(ConnectTimeout/time.Second)),
		"-o", "ServerAliveInterval=30", // scp too: who only receives does not notice that the other end is gone
		// The post-quantum warning repeats on every call and hides the result. IgnoreUnknown first, so a client older than
		// OpenSSH 10.1 accepts the line; UseKeychain stays ignored for who shares a macOS config.
		// One list with every option: ssh keeps the first IgnoreUnknown and ignores a second one.
		"-o", "IgnoreUnknown=WarnWeakCrypto,UseKeychain,ObscureKeystrokeTiming",
		"-o", "WarnWeakCrypto=no",
	}
	if s.KnownHosts != "" {
		a = append(a, "-o", "UserKnownHostsFile="+QuoteOption(filepath.ToSlash(s.KnownHosts)))
	}
	if w.tunneled {
		a = append(a, "-o", "ProxyCommand="+w.proxy.Command, "-o", "HostKeyAlias="+w.alias)
	}
	a = append(a, extra...)
	if s.KeyFile != "" {
		a = append(a, "-i", s.KeyFile)
	}
	if s.Port != 0 {
		a = append(a, portFlag, strconv.Itoa(s.Port))
	}
	return a
}

func (s *SSHExec) target(w way) string { return s.User + "@" + w.host }

// PathHost is host as scp and git write it before ":path": an IPv6 address goes in brackets, or it would end at its first colon.
func PathHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// GitSSHCommand is the GIT_SSH_COMMAND that makes git log in to this hub as gitsi does, without an alias in ~/.ssh/config.
// git runs it with sh: single quotes keep each argument whole.
func (s *SSHExec) GitSSHCommand() string {
	words := []string{"ssh"}
	for _, a := range s.options(s.way()) {
		words = append(words, "'"+strings.ReplaceAll(filepath.ToSlash(a), "'", `'\''`)+"'")
	}
	return strings.Join(words, " ")
}

// ConfigArgs are the arguments of `ssh -G` with the same options gitsi's runs use, so the options it prints are the real ones.
func (s *SSHExec) ConfigArgs() []string {
	w := s.way()
	return append(append(s.options(w), "-G"), endOfOptions, s.target(w))
}

// endOfOptions goes right before the target: whatever comes after it is never read as an ssh/scp option, even if user or host
// started with a dash (they are validated, this is the second barrier).
const endOfOptions = "--"

// trace reports a run when a Trace is configured. It shortens the remote command (it may carry base64 payloads).
func (s *SSHExec) trace(w way, what, command string, start time.Time, outcome string) {
	if s.Trace == nil {
		return
	}
	c := strings.Join(strings.Fields(command), " ")
	if len(c) > 140 {
		c = c[:140] + "..."
	}
	s.Trace(fmt.Sprintf("%s %s: %s  [%s, %d ms]", what, s.target(w), c, outcome, time.Since(start).Milliseconds()))
}

// classify turns the stderr of a run that took w into a failure with a cause and an action (nil when it does not recognize it).
// It reads w, not the route now: another connection may have changed it since that run started.
func (s *SSHExec) classify(w way, stderr string) *fault.Error {
	e := fault.Classify(stderr, fault.Where{Host: w.host, KeyFile: s.KeyFile})
	if e == nil {
		return nil
	}
	if !w.tunneled {
		if w.proxy != nil && s.Detour != nil && (e.Kind == fault.HostKey || e.Kind == fault.Unreachable) {
			s.Detour(w.addr)
			e.Passing = true // the next connection takes the tunnel, which requires the hub's own key
		}
		return e
	}
	// through the tunnel, the way there is what failed: the hub's address does not answer from this network anyway
	tunnel := w.proxy
	var t *fault.Error
	switch {
	case e.Kind == fault.HostKey && strings.Contains(stderr, "host key is known for"): // OpenSSH: "No ED25519 host key is known for ..."
		t = fault.New(fault.HostKey, "the hub's key for "+w.alias+" is not known on this machine, and a tunnel never pins a new one",
			"pair on the hub's network first (gitsi setup edge), or give its fingerprint: gitsi setup edge ... -tunnel "+tunnel.Host+" -hostkey SHA256:...")
	case e.Kind == fault.Unreachable || e.Kind == fault.NotConfigured && strings.Contains(e.Msg, "does not resolve"):
		t = fault.New(fault.Unreachable, "could not reach the hub through the tunnel ("+tunnel.Host+")",
			"the hub's address does not answer from this network. Check that the tunnel's command (hub.tunnel_command) works and its access has not expired, and that the hub and its tunnel are on. Details: gitsi check")
	default:
		return e
	}
	if t.Kind == fault.Unreachable && s.Expire != nil {
		s.Expire(w.addr)
	}
	t.Err = e.Err
	return t
}

// lockedBuffer is a bytes.Buffer safe between the goroutine copying the process's stderr and whoever reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// stderrKept is how much of a run's stderr is kept to classify it: its end, where ssh explains a failure. A long session (watch
// with -v, where the hub reports each frame) must not grow it without bound.
const stderrKept = 64 << 10

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Write(p)
	if l.b.Len() > 2*stderrKept {
		tail := append([]byte(nil), l.b.Bytes()[l.b.Len()-stderrKept:]...)
		l.b.Reset()
		l.b.Write(tail)
	}
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// runArgs builds the arguments for a remote command. With a Trace, ssh runs with -v so sshPhases can time its milestones.
func (s *SSHExec) runArgs(w way, command string) []string {
	a := s.options(w)
	if s.Trace != nil {
		a = append(a, "-v")
	}
	return append(a, endOfOptions, s.target(w), command)
}

// phases returns the milestone timer for a run when tracing (nil otherwise): it receives ssh's stderr and passes on to next
// all but -v's own lines.
func (s *SSHExec) phases(next io.Writer) *sshPhases {
	if s.Trace == nil {
		return nil
	}
	return newPhases(next)
}

// relay passes each line the remote end writes to stderr on to the trace: a hub asked for it (proto.Hello.Verbose) reports
// there what it did with each frame. Only for sessions (Stream): a command's stderr already reaches the user.
func (s *SSHExec) relay() io.Writer {
	return writerFunc(func(b []byte) (int, error) {
		if s.Trace != nil {
			s.Trace(strings.TrimRight(string(b), "\r\n"))
		}
		return len(b), nil
	})
}

// withPhases adds the milestones to a trace outcome.
func withPhases(outcome string, p *sshPhases) string {
	if p == nil {
		return outcome
	}
	p.flush()
	if m := p.String(); m != "" {
		return outcome + "; " + m
	}
	return outcome
}

// forwardArgs builds the arguments for local tunnels. Only -L, always on 127.0.0.1.
func (s *SSHExec) forwardArgs(w way, forwards []Forward) ([]string, error) {
	if len(forwards) == 0 {
		return nil, errors.New("no tunnels to open")
	}
	a := append(s.options(w), "-N", "-v", "-o", "ExitOnForwardFailure=yes", // -v tells when the ports are open (sshPhases)
		// ssh 9.5 and later delays small packets to hide typing rhythm, about 60 ms per database query; a tunnel carries no typing.
		// An older ssh does not know the option: commonOptions has it in IgnoreUnknown.
		"-o", "ObscureKeystrokeTiming=no")
	for _, f := range forwards {
		if f.LocalPort <= 0 || f.RemotePort <= 0 {
			return nil, fmt.Errorf("invalid port in tunnel: %+v", f)
		}
		rh := f.RemoteHost
		if rh == "" {
			rh = "127.0.0.1"
		}
		a = append(a, "-L", fmt.Sprintf("127.0.0.1:%d:%s:%d", f.LocalPort, rh, f.RemotePort))
	}
	return append(a, endOfOptions, s.target(w)), nil
}

// Run implements Transport.
func (s *SSHExec) Run(ctx context.Context, command string) (Result, error) {
	s.Settle(ctx)
	w := s.way()
	start := time.Now()
	cmd := openSSHCommand(ctx, s.binary(), s.runArgs(w, command)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	ph := s.phases(&errb)
	if ph != nil {
		cmd.Stdout, cmd.Stderr = ph.output(&out), ph
	}
	err := procx.Background(cmd).Run()
	outcome := withPhases("", ph) // flushes the last line into errb before it is read
	res := Result{Stdout: out.String(), Stderr: errb.String()}
	defer func() { s.trace(w, "ssh", command, start, fmt.Sprintf("exit %d", res.ExitCode)+outcome) }()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		if res.ExitCode == 255 { // 255 is ssh itself failing (network, key, host key), not the remote command
			if fe := s.classify(w, res.Stderr); fe != nil {
				return res, fe
			}
		}
		return res, nil // a non-zero exit code is not a transport failure
	}
	return res, err
}

type sshStream struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser
	stderr *lockedBuffer
	s      *SSHExec
	w      way       // the route it took, which explains its failure
	once   sync.Once // Close is called from several goroutines (cancellation, reader error, defer) and exec.Cmd.Wait is not concurrent-safe

	ph      *sshPhases // with gitsi -v: when the hub's first byte arrived, reported on Close
	command string
	start   time.Time
}

// Stderr returns what the remote process (or ssh) wrote to stderr: the cause of a greeting that never arrives.
func (st *sshStream) Stderr() string { return st.stderr.String() }

// Fault classifies the accumulated stderr (nil when unrecognized).
func (st *sshStream) Fault() *fault.Error { return st.s.classify(st.w, st.stderr.String()) }

func (st *sshStream) Read(p []byte) (int, error) {
	n, err := st.out.Read(p)
	if st.ph != nil && n > 0 {
		_, _ = st.ph.output(io.Discard).Write(p[:n]) // only times the first byte
	}
	return n, err
}
func (st *sshStream) Write(p []byte) (int, error) { return st.in.Write(p) }
func (st *sshStream) Close() error {
	st.once.Do(func() {
		_ = st.in.Close()
		_ = st.out.Close()
		if st.cmd.Process != nil {
			_ = st.cmd.Process.Kill()
		}
		_ = st.cmd.Wait()
		if st.ph != nil {
			st.s.trace(st.w, "ssh (channel)", st.command, st.start, withPhases("closed", st.ph))
		}
	})
	return nil
}

// Stream implements Transport.
func (s *SSHExec) Stream(ctx context.Context, command string) (Stream, error) {
	s.Settle(ctx)
	w := s.way()
	s.trace(w, "ssh (channel)", command, time.Now(), "open")
	cmd := openSSHCommand(ctx, s.binary(), s.runArgs(w, command)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errb := &lockedBuffer{}
	cmd.Stderr = errb
	ph := s.phases(io.MultiWriter(errb, s.relay()))
	if ph != nil {
		cmd.Stderr = ph
	}
	start := time.Now()
	cmd.WaitDelay = pipeWait
	if err := procx.Background(cmd).Start(); err != nil {
		return nil, err
	}
	return &sshStream{cmd: cmd, in: in, out: out, stderr: errb, s: s, w: w, ph: ph, command: command, start: start}, nil
}

// pipeWait is how long an ssh that ended may keep its output open through its ProxyCommand, which may outlive it.
const pipeWait = 2 * time.Second

type sshTunnel struct {
	cmd    *exec.Cmd
	stop   func() // ends ssh with what it started
	stderr *lockedBuffer
	phases *sshPhases
	opened chan struct{}
	s      *SSHExec
	w      way
}

// Opened implements TunnelOpener.
func (t *sshTunnel) Opened() <-chan struct{} { return t.opened }

// Fault classifies why the tunnel ended (nil when unrecognized).
func (t *sshTunnel) Fault() *fault.Error { return t.s.classify(t.w, t.stderr.String()) }

func (t *sshTunnel) Wait() error {
	err := t.cmd.Wait()
	t.stop()
	if t.phases != nil {
		t.phases.flush()
	}
	return err
}
func (t *sshTunnel) Close() error {
	t.stop()
	return nil
}

// Forward implements Transport.
func (s *SSHExec) Forward(ctx context.Context, forwards []Forward) (Tunnel, error) {
	s.Settle(ctx)
	w := s.way()
	var desc []string
	for _, f := range forwards {
		desc = append(desc, fmt.Sprintf("127.0.0.1:%d->%d", f.LocalPort, f.RemotePort))
	}
	s.trace(w, "ssh -L", strings.Join(desc, " "), time.Now(), "open")
	args, err := s.forwardArgs(w, forwards)
	if err != nil {
		return nil, err
	}
	cmd := openSSHCommand(ctx, s.binary(), args...)
	t := &sshTunnel{cmd: cmd, stderr: &lockedBuffer{}, opened: make(chan struct{}), s: s, w: w}
	t.phases = newPhases(t.stderr)
	t.phases.open = sync.OnceFunc(func() { close(t.opened) })
	cmd.Stderr = t.phases
	cmd.WaitDelay = pipeWait
	if runtime.GOOS == "windows" { // closing the window of svc up ends gitsi without a word: ssh would keep the ports
		t.stop, err = procx.StartTree(procx.Background(cmd))
	} else if err = cmd.Start(); err == nil { // in the terminal's group, which gets the hangup
		t.stop = func() { _ = cmd.Process.Kill() }
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// Fetcher brings a file from the hub to the edge (scp). Download only: the reverse operation does not exist.
type Fetcher interface {
	Fetch(ctx context.Context, remotePath, localPath string) error
}

var _ Fetcher = (*SSHExec)(nil)

// fetchArgs builds the scp arguments to download a file. legacy is scp's old protocol (OpenSSH before 9.0): there the remote path
// goes through the hub's shell, which would split a path with spaces or parentheses, so it is quoted. Double quotes work for PowerShell, cmd and
// a direct start alike, and the paths that reach here (safe.Path) carry no quotes or metacharacters. In SFTP mode (9.0 and later)
// the path is not interpreted by a shell and quotes would become part of the name, so it goes as is.
func (s *SSHExec) fetchArgs(w way, remotePath, localPath string, legacy bool) []string {
	if legacy && strings.ContainsAny(remotePath, legacyQuoted) {
		remotePath = `"` + remotePath + `"`
	}
	a := s.commonOptions(w, "-P", "-q")
	return append(a, endOfOptions, s.User+"@"+PathHost(w.host)+":"+remotePath, localPath)
}

// legacyQuoted are the characters of a path that the hub's shell would read as its own.
const legacyQuoted = " \t(),"

// legacySCP reports whether the OpenSSH that prints this version (`ssh -V`) still uses scp's old protocol by default: before 9.0.
// An unrecognized version counts as modern (SFTP), the default of every supported Windows today.
func legacySCP(version string) bool {
	m := opensshVersionRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	return major < 9
}

var opensshVersionRe = regexp.MustCompile(`OpenSSH_(?:for_Windows_)?(\d+)\.(\d+)`)

// sshVersion runs `<ssh> -V` (it prints to stderr). A variable so tests do not depend on the installed OpenSSH.
var sshVersion = func(ctx context.Context, bin string) string {
	out, _ := procx.Background(openSSHCommand(ctx, bin, "-V")).CombinedOutput()
	return string(out)
}

// Fetch implements Fetcher with the system's scp.exe.
func (s *SSHExec) Fetch(ctx context.Context, remotePath, localPath string) error {
	s.Settle(ctx)
	bin := s.SCPBinary
	if bin == "" {
		bin = "scp"
	}
	// scp has no -V: the version is asked to ssh, which ships in the same OpenSSH. Only when it matters.
	legacy := strings.ContainsAny(remotePath, legacyQuoted) && legacySCP(sshVersion(ctx, s.binary()))
	w := s.way()
	cmd := openSSHCommand(ctx, bin, s.fetchArgs(w, remotePath, localPath, legacy)...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	start := time.Now()
	runErr := procx.Background(cmd).Run()
	s.trace(w, "scp", remotePath+" -> "+localPath, start, map[bool]string{true: "ok", false: "failed"}[runErr == nil])
	if err := runErr; err != nil {
		if fe := s.classify(w, errb.String()); fe != nil {
			return fe
		}
		return fmt.Errorf("scp failed: %w: %s", err, errb.String())
	}
	return nil
}

var (
	_ Executor = (*SSHExec)(nil)
	_ Caller   = (*SSHExec)(nil)
	_ Sheller  = (*SSHExec)(nil)
)

// Shell implements Sheller: ssh asks for a terminal and runs no command, so the hub starts its user's shell. ssh gets this
// console, not a background one: it reads the keys, and it alone answers Ctrl+C.
func (s *SSHExec) Shell(ctx context.Context, in io.Reader, out, errw io.Writer) (int, error) {
	s.Settle(ctx)
	w := s.way()
	start := time.Now()
	cmd := openSSHCommand(context.WithoutCancel(ctx), s.binary(), append(s.options(w), "-t", endOfOptions, s.target(w))...)
	errb := &lockedBuffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, io.MultiWriter(errw, errb)
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return 0, err
	}
	code := cmd.ProcessState.ExitCode()
	s.trace(w, "ssh (shell)", "", start, fmt.Sprintf("exit %d", code))
	if code == 255 { // ssh itself failed, or the connection dropped
		if fe := s.classify(w, errb.String()); fe != nil {
			return code, fe
		}
	}
	return code, nil
}

// Exec implements Executor.
func (s *SSHExec) Exec(ctx context.Context, command string, stdout, stderr io.Writer) (int, error) {
	return s.Call(ctx, command, nil, stdout, stderr)
}

// Call implements Caller. A nil stdin is an empty input.
func (s *SSHExec) Call(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (code int, err error) {
	s.Settle(ctx)
	w := s.way()
	start := time.Now()
	cmd := openSSHCommand(ctx, s.binary(), s.runArgs(w, command)...)
	cmd.Stdin = stdin
	errb := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = stdout, io.MultiWriter(stderr, errb) // live for the user and a copy to classify
	ph := s.phases(cmd.Stderr)
	if ph != nil {
		cmd.Stdout, cmd.Stderr = ph.output(stdout), ph
	}
	err = procx.Background(cmd).Run()
	outcome := withPhases("", ph)
	defer func() { s.trace(w, "ssh (live)", command, start, fmt.Sprintf("exit %d", code)+outcome) }()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == 255 { // ssh itself failed (network, key, host key), not the remote command
			if fe := s.classify(w, errb.String()); fe != nil {
				return 255, fe
			}
		}
		return ee.ExitCode(), nil
	}
	return 0, err
}
