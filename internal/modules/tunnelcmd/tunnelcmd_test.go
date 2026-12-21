package tunnelcmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/wstunnel/wstest"
)

// echoTunnel starts a tunnel that sends back each message it gets (status, when not 0, refuses the upgrade), trusted by proxy.
func echoTunnel(t *testing.T, status int) *wstest.Server {
	t.Helper()
	srv := wstest.New(t, wstest.Echo)
	srv.Status = status
	old := tlsConfig
	tlsConfig = srv.TLS()
	t.Cleanup(func() { tlsConfig = old })
	return srv
}

// ssh's bytes go through the tunnel and come back on stdout, with the service token from the environment in the upgrade.
func TestTunnelProxyCarriesSSHThroughTheTunnel(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "s3cret")
	srv := echoTunnel(t, 0)
	host := srv.Host()
	var out, errb bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("SSH-2.0-OpenSSH_9.5\r\n"), Stdout: &out, Stderr: &errb}
	if err := proxy(context.Background(), env, []string{host}); err != nil {
		t.Fatalf("%v %s", err, errb.String())
	}
	if seen := <-srv.Headers; out.String() != "SSH-2.0-OpenSSH_9.5\r\n" || seen.Get("CF-Access-Client-Id") != "id.access" {
		t.Fatalf("out %q, headers %v", out.String(), seen)
	}
}

// A refused upgrade says what to do: save a token, or a new one when the saved one was refused.
func TestTunnelProxySaysWhatToDoWhenRefused(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "")
	host := echoTunnel(t, http.StatusForbidden).Host()
	env := &module.Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	if err := proxy(context.Background(), env, []string{host}); err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "may require a service token") {
		t.Fatalf("%v", err)
	}
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "old")
	if err := proxy(context.Background(), env, []string{host}); err == nil || !strings.Contains(err.Error(), "wrong or expired") {
		t.Fatalf("%v", err)
	}
	for _, args := range [][]string{nil, {""}, {"-h"}, {"a", "b"}} {
		if err := proxy(context.Background(), env, args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// The provider answering for a hub whose tunnel is down (Cloudflare's 530) is not a token problem: it says to look at the hub.
func TestTunnelProxyTellsADownHubFromARefusedToken(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "s3cret")
	host := echoTunnel(t, 530).Host()
	env := &module.Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	err := proxy(context.Background(), env, []string{host})
	if err == nil || !strings.Contains(err.Error(), "530") || !strings.Contains(err.Error(), "is the hub on") || strings.Contains(err.Error(), "token") {
		t.Fatalf("%v", err)
	}
}
