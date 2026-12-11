package devstack

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"io"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TargetCheck performs a read-only protocol check from the edge before cutover.
//
// A protocol is data: Send is written once the connection (and the TLS handshake, if TLS) is open, and the reply must start with
// one of Expect (no Expect: opening the connection is the whole check). Escapes such as \r, \n and \x00 are understood. The
// kinds postgres, redis-tls, sftp, smtp, smtps and tcp are shortcuts for these three fields; explicit fields win over them.
type TargetCheck struct {
	Kind         string     `json:"kind"`
	TLS          bool       `json:"tls,omitempty"`
	Send         string     `json:"send,omitempty"`
	Expect       stringList `json:"expect,omitempty"`
	TLSNameVar   string     `json:"tls_name_var,omitempty"`
	PathVar      string     `json:"path_var,omitempty"`
	TransportVar string     `json:"transport_var,omitempty"`
}

// stringList reads a YAML/JSON scalar or a list.
type stringList []string

func (l *stringList) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*l = stringList{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(l))
}

// checkShortcuts are the kinds that are only a TLS flag, a request and the replies that count as healthy.
var checkShortcuts = map[string]TargetCheck{
	"postgres":  {Send: `\x00\x00\x00\x08\x04\xd2\x16\x2f`, Expect: stringList{"N", "S"}},
	"redis-tls": {TLS: true, Send: `*1\r\n$4\r\nPING\r\n`, Expect: stringList{"+PONG", "-NOAUTH "}},
	"sftp":      {Expect: stringList{"SSH-2.0-"}},
	"smtp":      {Expect: stringList{"220 ", "220-"}},
	"smtps":     {TLS: true, Expect: stringList{"220 ", "220-"}},
	"tcp":       {},
}

func (c TargetCheck) validate() error {
	_, shortcut := checkShortcuts[c.Kind]
	switch {
	case c.Kind == "http" || c.Kind == "https" || c.Kind == "oracle" || c.Kind == "mail" || shortcut:
	case c.Kind == "" && (c.Send != "" || len(c.Expect) > 0 || c.TLS):
	default:
		return errors.New("unknown protocol check")
	}
	if _, err := unescape(c.Send); err != nil {
		return fmt.Errorf("check send: %w", err)
	}
	if c.Kind == "mail" && c.TransportVar == "" || c.Kind != "mail" && c.TransportVar != "" {
		return errors.New("only a mail check requires a transport variable")
	}
	for _, key := range []string{c.TLSNameVar, c.PathVar, c.TransportVar} {
		if key != "" && !variablePattern.MatchString(key) {
			return errors.New("invalid protocol check variable")
		}
	}
	return nil
}

type checkOptions struct {
	kind, address, host, port, tlsName, path string
	tls                                      bool       // explicit tls: true in the manifest
	send                                     string     // explicit send, escaped
	expect                                   stringList // explicit expect
}

func requiresTLS(kind string) bool { return kind == "https" || checkShortcuts[kind].TLS }

// unescape turns the manifest's text (\r, \n, \x00...) into the bytes it stands for.
func unescape(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	if strings.ContainsAny(s, "\"") {
		return nil, errors.New("a double quote must be written \\\"")
	}
	text, err := strconv.Unquote(`"` + s + `"`)
	return []byte(text), err
}

// matchesPrefix reads just enough of r to decide whether it starts with one of the prefixes.
func matchesPrefix(r io.Reader, prefixes []string) bool {
	shortest, longest := len(prefixes[0]), 0
	for _, p := range prefixes {
		shortest, longest = min(shortest, len(p)), max(longest, len(p))
	}
	buf := make([]byte, longest)
	n, err := io.ReadAtLeast(r, buf, shortest)
	if err != nil {
		return false
	}
	for _, p := range prefixes {
		if len(p) > n && strings.HasPrefix(p, string(buf[:n])) { // a longer reply is still arriving
			if m, _ := io.ReadFull(r, buf[n:len(p)]); m == len(p)-n {
				n = len(p)
			}
		}
		if n >= len(p) && string(buf[:len(p)]) == p {
			return true
		}
	}
	return false
}

// TargetKeys reports the machine variables required by a selected destination.
func (e Engine) TargetKeys(t Target) []string {
	keys := []string{t.AddressVar}
	if t.Check == nil {
		return keys
	}
	kind := t.Check.Kind
	if kind == "mail" {
		keys = append(keys, t.Check.TransportVar)
		kind = e.EdgeValue(t.Check.TransportVar)
	}
	host, _, _ := net.SplitHostPort(e.EdgeValue(t.AddressVar))
	if t.Check.TLSNameVar != "" && (t.Check.TLS || requiresTLS(kind)) && net.ParseIP(host) != nil {
		keys = append(keys, t.Check.TLSNameVar)
	}
	return keys
}

var checkPath = regexp.MustCompile(`^/[A-Za-z0-9_./?%=&,+:-]*$`)

func (e Engine) targetOptions(t Target) (checkOptions, error) {
	o := checkOptions{address: e.EdgeValue(t.AddressVar), path: "/"}
	if !validEndpoint(o.address) {
		return o, keyError(t.AddressVar, "edge variable %s must supply a valid host:port for %s", t.AddressVar, t.Protocol)
	}
	o.host, o.port, _ = net.SplitHostPort(o.address)
	if t.Check == nil {
		return o, nil
	}
	c := *t.Check
	o.kind, o.tls, o.send, o.expect = c.Kind, c.TLS, c.Send, c.Expect
	if o.kind == "mail" {
		o.kind = e.EdgeValue(c.TransportVar)
		switch o.kind {
		case "https", "smtp", "smtps":
		default:
			return o, keyError(c.TransportVar, "edge variable %s must be https, smtp or smtps", c.TransportVar)
		}
	}
	if c.PathVar != "" && e.EdgeValue(c.PathVar) != "" {
		o.path = e.EdgeValue(c.PathVar)
		if !checkPath.MatchString(o.path) || strings.HasPrefix(o.path, "//") {
			return o, keyError(c.PathVar, "edge variable %s must be an HTTP request path", c.PathVar)
		}
	}
	if c.TLSNameVar != "" {
		o.tlsName = e.EdgeValue(c.TLSNameVar)
	}
	if o.tlsName == "" && (o.tls || requiresTLS(o.kind)) {
		if net.ParseIP(o.host) != nil {
			if c.TLSNameVar == "" {
				return o, errors.New("TLS check for an IP address requires tls_name_var")
			}
			return o, keyError(c.TLSNameVar, "edge variable %s is required for a TLS check against an IP address", c.TLSNameVar)
		}
		o.tlsName = o.host
	}
	if o.tlsName != "" && !hostPattern.MatchString(o.tlsName) {
		return o, keyError(c.TLSNameVar, "edge variable %s must be a valid TLS server name", c.TLSNameVar)
	}
	return o, nil
}

// probeCheck resolves the application-protocol check the hub gateway runs through the relay after cutover, from the target's
// check alone. It returns a spec only for the kinds whose request and replies are constants (postgres, sftp, smtp, an explicit
// send/expect): those need nothing from the edge, so the hub can run them over the stream the gateway opens.
//
// shortcut: TLS kinds (redis-tls, https, smtps) and http/oracle/mail are left as the plain TCP open, because a TLS check
// through the relay needs the destination's server name, which is an edge value the hub does not hold. The edge's own preflight
// already runs the full protocol check, TLS included, against DEV. Upgrade when the edge passes its resolved spec to the hub.
func (e Engine) probeCheck(t Target) *gateway.ProbeCheck {
	c := t.Check
	if c == nil || c.TLS || requiresTLS(c.Kind) || c.Kind == "http" || c.Kind == "oracle" || c.Kind == "mail" {
		return nil
	}
	shortcut := checkShortcuts[c.Kind]
	send := cmp.Or(c.Send, shortcut.Send)
	expect := []string(shortcut.Expect)
	if len(c.Expect) > 0 {
		expect = c.Expect
	}
	raw, err := unescape(send)
	if err != nil || len(raw) == 0 && len(expect) == 0 {
		return nil // nothing beyond a TCP open (for example kind tcp): the plain probe already covers it
	}
	return &gateway.ProbeCheck{Send: raw, Expect: expect}
}

// CheckTarget verifies reachability and the declared application protocol from the edge.
func (e Engine) CheckTarget(ctx context.Context, t Target) error {
	o, err := e.targetOptions(t)
	if err != nil {
		return err
	}
	if t.Provider != "" { // the edge answers this one itself: what has to work is the provider
		if host, _, _ := net.SplitHostPort(o.address); host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return keyError(t.AddressVar, "edge variable %s must be a loopback address: the edge serves this destination", t.AddressVar)
		}
		if t.Provider == "azd-token" {
			_, _, err := gateway.AzdToken(ctx, "")
			return err
		}
		if e.Provider != nil {
			return e.Provider(t.Provider)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if o.kind == "oracle" {
		descriptor := "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=" + o.host + ")(PORT=" + o.port + "))(CONNECT_DATA=(SERVICE_NAME=devstack-probe)))"
		out, err := e.Run(ctx, e.Source, nil, nil, "tnsping", descriptor, "1")
		if err == nil {
			return nil
		}
		if _, missing := exec.LookPath("tnsping"); missing == nil { // tnsping exists: its answer stands
			return errors.New("Oracle Net tnsping check failed" + tnspingReason(err, out))
		}
		// shortcut: without the Oracle client tools only the TCP listener is checked (not the Oracle Net handshake); install tnsping for the full check
		conn, dialErr := net.DialTimeout("tcp", o.address, 5*time.Second)
		if dialErr != nil {
			return fmt.Errorf("edge cannot connect to the configured %s destination (%s)", t.Protocol, dialReason(dialErr))
		}
		return conn.Close()
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", o.address)
	if err != nil {
		return fmt.Errorf("edge cannot connect to the configured %s destination (%s)", t.Protocol, dialReason(err))
	}
	defer conn.Close()
	if t.Check != nil {
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			return errors.New("cannot set destination check deadline")
		}
		var stream io.ReadWriter = conn
		if o.tls || requiresTLS(o.kind) {
			tlsConn := tls.Client(conn, &tls.Config{ServerName: o.tlsName, MinVersion: tls.VersionTLS12})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				return fmt.Errorf("%s TLS verification failed (%s)", t.Protocol, tlsReason(err))
			}
			stream = tlsConn
		}
		if err := checkProtocol(stream, o); err != nil {
			return fmt.Errorf("%s protocol check failed (%s)", t.Protocol, protocolReason(err))
		}
	}
	return nil
}

// The reasons below say what kind of failure it was, never the address, the host name or anything the peer sent.
// tnspingReason says why tnsping failed: not installed here, or the last TNS error line it printed.
func tnspingReason(err error, out []byte) string {
	if errors.Is(err, exec.ErrNotFound) {
		return " (tnsping is not installed on this machine: install the Oracle client tools and put them in PATH)"
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); strings.Contains(line, "TNS-") {
			return " (" + line + ")"
		}
	}
	return ""
}

func dialReason(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "refused"):
		return "connection refused: nothing listens there"
	case strings.Contains(text, "timeout") || strings.Contains(text, "timed out") || errors.Is(err, context.DeadlineExceeded):
		return "timed out: is the VPN up and the address right?"
	case strings.Contains(text, "no such host") || strings.Contains(text, "lookup"):
		return "the host name does not resolve"
	}
	return "the address is not reachable from this machine"
}

func tlsReason(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "certificate") && (strings.Contains(text, "name") || strings.Contains(text, "valid for")):
		return "the certificate is not valid for the TLS name: check the tls_name variable"
	case strings.Contains(text, "unknown authority") || strings.Contains(text, "untrusted"):
		return "the certificate authority is not trusted by this machine"
	case strings.Contains(text, "expired"):
		return "the certificate is expired"
	case strings.Contains(text, "first record") || strings.Contains(text, "protocol version") || strings.Contains(text, "eof"):
		return "the server does not speak TLS here"
	}
	return "the TLS handshake failed"
}

type statusError int

func (s statusError) Error() string { return fmt.Sprintf("HTTP status %d", int(s)) }

func protocolReason(err error) string {
	var status statusError
	switch {
	case errors.As(err, &status):
		return status.Error() + ": the service answered with an error: is it up, and is the path variable right?"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || closedByPeer(err):
		return "the server closed the connection without answering: it may expect TLS (use kind https) or a different protocol"
	case errors.Is(err, errUnexpected):
		return "the server answered something this check does not recognise"
	}
	return "no valid answer: the server may expect TLS (kind https) or another protocol"
}

func closedByPeer(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "eof") || strings.Contains(text, "reset") || strings.Contains(text, "forcibly") || strings.Contains(text, "closed") || strings.Contains(text, "aborted") || strings.Contains(text, "broken pipe")
}

var errUnexpected = errors.New("unexpected protocol response")

func checkProtocol(conn io.ReadWriter, o checkOptions) error {
	reader := bufio.NewReader(io.LimitReader(conn, 16<<10))
	invalid := errUnexpected
	switch o.kind {
	case "http", "https":
		req, err := http.NewRequest(http.MethodHead, o.kind+"://"+o.address+o.path, nil)
		if err != nil {
			return err
		}
		if o.tlsName != "" {
			req.Host = o.tlsName
		}
		req.Close = true
		if err := req.Write(conn); err != nil {
			return err
		}
		res, err := http.ReadResponse(reader, req)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode >= 200 && res.StatusCode <= 499 {
			return nil
		}
		return statusError(res.StatusCode)
	default:
		shortcut := checkShortcuts[o.kind]
		send, expect := cmp.Or(o.send, shortcut.Send), []string(shortcut.Expect)
		if len(o.expect) > 0 {
			expect = o.expect
		}
		request, err := unescape(send)
		if err != nil {
			return err
		}
		if len(request) > 0 {
			if _, err := conn.Write(request); err != nil {
				return err
			}
		}
		if len(expect) == 0 || matchesPrefix(reader, expect) {
			return nil // no expectation: the connection opening is the whole check (a server that speaks only after a valid client, such as IBM MQ)
		}
	}
	return invalid
}
