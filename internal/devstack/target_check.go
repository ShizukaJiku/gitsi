package devstack

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// TargetCheck performs a read-only protocol check from the edge before cutover.
type TargetCheck struct {
	Kind         string `json:"kind"`
	TLSNameVar   string `json:"tls_name_var,omitempty"`
	PathVar      string `json:"path_var,omitempty"`
	TransportVar string `json:"transport_var,omitempty"`
}

func (c TargetCheck) validate() error {
	switch c.Kind {
	case "http", "https", "postgres", "oracle", "redis-tls", "sftp", "mail", "tcp":
	default:
		return errors.New("unknown protocol check")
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
}

func requiresTLS(kind string) bool {
	return kind == "https" || kind == "redis-tls" || kind == "smtps"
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
	if t.Check.TLSNameVar != "" && requiresTLS(kind) && net.ParseIP(host) != nil {
		keys = append(keys, t.Check.TLSNameVar)
	}
	return keys
}

var checkPath = regexp.MustCompile(`^/[A-Za-z0-9_./?%=&,+:-]*$`)

func (e Engine) targetOptions(t Target) (checkOptions, error) {
	o := checkOptions{address: e.EdgeValue(t.AddressVar), path: "/"}
	if !validEndpoint(o.address) {
		return o, fmt.Errorf("edge variable %s must supply a valid host:port for %s", t.AddressVar, t.Protocol)
	}
	o.host, o.port, _ = net.SplitHostPort(o.address)
	if t.Check == nil {
		return o, nil
	}
	c := *t.Check
	o.kind = c.Kind
	if o.kind == "mail" {
		o.kind = e.EdgeValue(c.TransportVar)
		switch o.kind {
		case "https", "smtp", "smtps":
		default:
			return o, fmt.Errorf("edge variable %s must be https, smtp or smtps", c.TransportVar)
		}
	}
	if c.PathVar != "" && e.EdgeValue(c.PathVar) != "" {
		o.path = e.EdgeValue(c.PathVar)
		if !checkPath.MatchString(o.path) || strings.HasPrefix(o.path, "//") {
			return o, fmt.Errorf("edge variable %s must be an HTTP request path", c.PathVar)
		}
	}
	if c.TLSNameVar != "" {
		o.tlsName = e.EdgeValue(c.TLSNameVar)
	}
	if o.tlsName == "" && requiresTLS(o.kind) {
		if net.ParseIP(o.host) != nil {
			if c.TLSNameVar == "" {
				return o, errors.New("TLS check for an IP address requires tls_name_var")
			}
			return o, fmt.Errorf("edge variable %s is required for a TLS check against an IP address", c.TLSNameVar)
		}
		o.tlsName = o.host
	}
	if o.tlsName != "" && !hostPattern.MatchString(o.tlsName) {
		return o, fmt.Errorf("edge variable %s must be a valid TLS server name", c.TLSNameVar)
	}
	return o, nil
}

// CheckTarget verifies reachability and the declared application protocol from the edge.
func (e Engine) CheckTarget(ctx context.Context, t Target) error {
	o, err := e.targetOptions(t)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if o.kind == "oracle" {
		descriptor := "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=" + o.host + ")(PORT=" + o.port + "))(CONNECT_DATA=(SERVICE_NAME=devstack-probe)))"
		if _, err := e.Run(ctx, e.Source, nil, nil, "tnsping", descriptor, "1"); err != nil {
			return errors.New("Oracle Net tnsping check failed")
		}
		return nil
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", o.address)
	if err != nil {
		return fmt.Errorf("edge cannot connect to the configured %s destination", t.Protocol)
	}
	defer conn.Close()
	if t.Check != nil {
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			return errors.New("cannot set destination check deadline")
		}
		var stream io.ReadWriter = conn
		if requiresTLS(o.kind) {
			tlsConn := tls.Client(conn, &tls.Config{ServerName: o.tlsName, MinVersion: tls.VersionTLS12})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				return fmt.Errorf("%s TLS verification failed", t.Protocol)
			}
			stream = tlsConn
		}
		if err := checkProtocol(stream, o); err != nil {
			return fmt.Errorf("%s protocol check failed", t.Protocol)
		}
	}
	return nil
}

func checkProtocol(conn io.ReadWriter, o checkOptions) error {
	reader := bufio.NewReader(io.LimitReader(conn, 16<<10))
	invalid := errors.New("unexpected protocol response")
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
	case "postgres":
		if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
			return err
		}
		b, err := reader.ReadByte()
		if err == nil && (b == 'N' || b == 'S') {
			return nil
		}
	case "redis-tls":
		if _, err := io.WriteString(conn, "*1\r\n$4\r\nPING\r\n"); err != nil {
			return err
		}
		line, _ := reader.ReadString('\n')
		if strings.TrimSpace(line) == "+PONG" || strings.HasPrefix(line, "-NOAUTH ") {
			return nil
		}
	case "tcp":
		return nil // the connection opening is the whole check (a protocol that speaks only after a valid client, such as IBM MQ)
	case "sftp":
		line, _ := reader.ReadString('\n')
		if strings.HasPrefix(line, "SSH-2.0-") {
			return nil
		}
	case "smtp", "smtps":
		line, _ := reader.ReadString('\n')
		if strings.HasPrefix(line, "220 ") || strings.HasPrefix(line, "220-") {
			return nil
		}
	}
	return invalid
}
