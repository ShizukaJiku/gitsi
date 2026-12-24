package devstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTargetCheckFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		err        error
		class      func(error) string
	}{
		{"connection refused", "connection refused", errors.New("dial tcp: connection refused"), dialReason},
		{"timeout", "timed out", errors.New("i/o timeout"), dialReason},
		{"lookup", "does not resolve", errors.New("lookup secret.example: no such host"), dialReason},
		{"unreachable", "not reachable", errors.New("network unreachable"), dialReason},
		{"certificate name", "not valid for the TLS name", errors.New("certificate is not valid for requested name"), tlsReason},
		{"authority", "not trusted", errors.New("x509: unknown authority"), tlsReason},
		{"expired", "expired", errors.New("certificate expired"), tlsReason},
		{"not tls", "does not speak TLS", errors.New("first record does not look like a TLS handshake"), tlsReason},
		{"other tls", "handshake failed", errors.New("handshake failed"), tlsReason},
		{"http status", "HTTP status 503", statusError(503), protocolReason},
		{"eof", "closed the connection", io.EOF, protocolReason},
		{"unexpected", "does not recognise", errUnexpected, protocolReason},
		{"other protocol", "no valid answer", errors.New("read failed"), protocolReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.class(tc.err); !strings.Contains(got, tc.want) {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTargetProtocolChecks(t *testing.T) {
	for _, tc := range []struct {
		kind, response, request string
	}{
		{"postgres", "S", "\x00\x00\x00\x08\x04\xd2\x16\x2f"},
		{"redis-tls", "-NOAUTH Authentication required.\r\n", "*1\r\n$4\r\nPING\r\n"},
		{"sftp", "SSH-2.0-OpenSSH\r\n", ""},
		{"smtp", "220 fixture ESMTP\r\n", ""},
		{"smtps", "220-fixture ESMTP\r\n", ""},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var sent bytes.Buffer
			stream := struct {
				io.Reader
				io.Writer
			}{strings.NewReader(tc.response), &sent}
			if err := checkProtocol(&stream, checkOptions{kind: tc.kind}); err != nil || sent.String() != tc.request {
				t.Fatalf("check returned %v, sent %q", err, sent.String())
			}
			stream.Reader = strings.NewReader("invalid protocol\r\n")
			if err := checkProtocol(&stream, checkOptions{kind: tc.kind}); err == nil {
				t.Fatal("invalid protocol response accepted")
			}
		})
	}
}

func TestHTTPTargetCheckOnlySendsHead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodHead || req.Host != "probe.example" || req.URL.RequestURI() != "/ready?scope=fixture" {
			t.Errorf("unexpected probe method %s, host %s, path %s", req.Method, req.Host, req.URL.RequestURI())
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	check := Target{Protocol: "fixture HTTP", AddressVar: "TEST_DESTINATION", Check: &TargetCheck{
		Kind: "http", PathVar: "TEST_PATH", TLSNameVar: "TEST_NAME",
	}}
	e := Engine{EdgeValues: map[string]string{
		"TEST_DESTINATION": server.Listener.Addr().String(),
		"TEST_PATH":        "/ready?scope=fixture",
		"TEST_NAME":        "probe.example",
	}}
	if _, err := e.CheckTarget(t.Context(), check); err != nil {
		t.Fatal(err)
	}
	e.EdgeValues["TEST_PATH"] = "//elsewhere.example/ready"
	if _, err := e.targetOptions(check); err == nil {
		t.Fatal("network-path reference accepted")
	}
}

func TestTLSCheckRequiresNameForIPAndTrustsSystemRoots(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("untrusted server received an HTTP request")
	}))
	defer server.Close()
	check := Target{Protocol: "fixture HTTPS", AddressVar: "TEST_DESTINATION", Check: &TargetCheck{Kind: "https", TLSNameVar: "TEST_NAME"}}
	e := Engine{EdgeValues: map[string]string{"TEST_DESTINATION": server.Listener.Addr().String()}}
	if _, err := e.CheckTarget(t.Context(), check); err == nil || !strings.Contains(err.Error(), "TEST_NAME") {
		t.Fatalf("missing TLS name error: %v", err)
	}
	e.EdgeValues["TEST_NAME"] = "example.com"
	if _, err := e.CheckTarget(t.Context(), check); err == nil || !strings.Contains(err.Error(), "TLS verification failed") {
		t.Fatalf("untrusted TLS error: %v", err)
	}
}

func TestTCPTargetCheckNeedsNoResponse(t *testing.T) {
	var sent bytes.Buffer
	stream := struct {
		io.Reader
		io.Writer
	}{strings.NewReader(""), &sent}
	if err := checkProtocol(&stream, checkOptions{kind: "tcp"}); err != nil || sent.Len() != 0 {
		t.Fatalf("tcp check returned %v, sent %q", err, sent.String())
	}
	if err := (TargetCheck{Kind: "tcp"}).validate(); err != nil {
		t.Fatal(err)
	}
}

// A failed check says what kind of failure it was, without the address or anything the peer sent.
func TestTargetCheckFailuresSayWhy(t *testing.T) {
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer status.Close()
	target := Target{Protocol: "fixture HTTP", AddressVar: "ADDR", Check: &TargetCheck{Kind: "http"}}
	e := Engine{EdgeValues: map[string]string{"ADDR": status.Listener.Addr().String()}}
	if _, err := e.CheckTarget(t.Context(), target); err == nil || !strings.Contains(err.Error(), "HTTP status 502") {
		t.Fatalf("a 502 must be named: %v", err)
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := closed.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	defer closed.Close()
	e.EdgeValues["ADDR"] = closed.Addr().String()
	_, err = e.CheckTarget(t.Context(), target)
	if err == nil || !strings.Contains(err.Error(), "closed the connection") {
		t.Fatalf("a closed connection must be named: %v", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("the address must not appear: %v", err)
	}
	addr := closed.Addr().String()
	closed.Close()
	e.EdgeValues["ADDR"] = addr
	if _, err := e.CheckTarget(t.Context(), target); err == nil || !strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("a refused connection must be named without the address: %v", err)
	}
}

func TestProviderTargetChecksUseOnlyAConfiguredLoopbackProvider(t *testing.T) {
	target := Target{Protocol: "fixture provider", AddressVar: "EDGE_ADDR", Provider: "fixture"}
	e := Engine{EdgeValues: map[string]string{"EDGE_ADDR": "127.0.0.1:4321"}}
	called := ""
	e.Provider = func(name string) error { called = name; return nil }
	if _, err := e.CheckTarget(t.Context(), target); err != nil || called != "fixture" {
		t.Fatalf("provider preflight = %v, called %q", err, called)
	}
	e.Provider = nil // on the hub no local provider executable is expected
	if _, err := e.CheckTarget(t.Context(), target); err != nil {
		t.Fatalf("hub-side provider preflight: %v", err)
	}
	e.EdgeValues["EDGE_ADDR"] = "example.invalid:4321"
	if _, err := e.CheckTarget(t.Context(), target); err == nil || !strings.Contains(err.Error(), "loopback address") {
		t.Fatalf("non-loopback provider address: %v", err)
	}
}

func TestCheckAsDataSendsAndExpects(t *testing.T) {
	var c TargetCheck
	if err := json.Unmarshal([]byte(`{"send":"HELLO\\r\\n","expect":"+OK"}`), &c); err != nil || c.validate() != nil {
		t.Fatalf("%v %v", err, c.validate())
	}
	o := checkOptions{send: c.Send, expect: c.Expect}
	var sent bytes.Buffer
	stream := struct {
		io.Reader
		io.Writer
	}{io.MultiReader(strings.NewReader("+"), strings.NewReader("OK ready\r\n")), &sent} // the reply arrives in two pieces
	if err := checkProtocol(&stream, o); err != nil || sent.String() != "HELLO\r\n" {
		t.Fatalf("%v sent %q", err, sent.String())
	}
	stream.Reader = strings.NewReader("-ERR\r\n")
	if err := checkProtocol(&stream, o); err == nil {
		t.Fatal("an unexpected reply was accepted")
	}
	for _, bad := range []TargetCheck{{}, {Kind: "gopher"}, {Send: `a"b`}, {Send: `\q`}} {
		if bad.validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestProbeCheckResolvesStaticKindsOnly(t *testing.T) {
	var e Engine
	// postgres: a static request and the replies that count, no edge value needed.
	if c := e.probeCheck(Target{Check: &TargetCheck{Kind: "postgres"}}); c == nil || len(c.Send) == 0 || len(c.Expect) != 2 {
		t.Fatalf("postgres should resolve to a send/expect probe: %+v", c)
	}
	// sftp: a reply prefix, no request.
	if c := e.probeCheck(Target{Check: &TargetCheck{Kind: "sftp"}}); c == nil || len(c.Send) != 0 || len(c.Expect) != 1 {
		t.Fatalf("sftp should resolve to an expect-only probe: %+v", c)
	}
	// TLS kinds, http/mail, tcp and no check: left as the plain TCP probe.
	for _, t2 := range []Target{
		{Check: &TargetCheck{Kind: "redis-tls"}},
		{Check: &TargetCheck{Kind: "https"}},
		{Check: &TargetCheck{Kind: "tcp"}},
		{},
	} {
		if c := e.probeCheck(t2); c != nil {
			t.Fatalf("%+v must stay a TCP probe, got %+v", t2.Check, c)
		}
	}
}

// An empty reply matches anything: the check would pass whatever the server answers.
func TestACheckRefusesAnEmptyExpect(t *testing.T) {
	for _, expect := range []stringList{{""}, {"+PONG", ""}} {
		if err := (TargetCheck{Kind: "tcp", Expect: expect}).validate(); err == nil || !strings.Contains(err.Error(), "check expect") {
			t.Errorf("%q: %v", expect, err)
		}
	}
	if err := (TargetCheck{Kind: "tcp"}).validate(); err != nil {
		t.Errorf("without expect the connection is the check: %v", err)
	}
}
