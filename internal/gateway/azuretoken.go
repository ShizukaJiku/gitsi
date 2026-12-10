package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TokenHeader is the secret-less guard of the token endpoint: the managed-identity client sends IDENTITY_HEADER back in
// X-IDENTITY-HEADER, and the devstack sets it to this value. It keeps stray requests out; it is not a credential.
const TokenHeader = "gitsi"

var tokenResource = regexp.MustCompile(`^https://[A-Za-z0-9.-]+/?$`)

// TokenSource returns an access token for scope and when it expires.
type TokenSource func(ctx context.Context, scope string) (token string, expires time.Time, err error)

// AzdToken is the TokenSource backed by the Azure Developer CLI signed in on this machine: `azd auth token`.
func AzdToken(ctx context.Context, scope string) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := []string{"auth", "token", "--output", "json"}
	if scope != "" {
		args = append(args, "--scope", scope)
	}
	out, err := exec.CommandContext(ctx, "azd", args...).Output()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("azd auth token failed (run `azd auth login`): %w", err)
	}
	var reply struct {
		Token     string `json:"token"`
		ExpiresOn string `json:"expiresOn"`
	}
	if err := json.Unmarshal(out, &reply); err != nil || reply.Token == "" {
		return "", time.Time{}, errors.New("azd auth token returned no token")
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, reply.ExpiresOn); err == nil {
			return reply.Token, t, nil
		}
	}
	return reply.Token, time.Now().Add(30 * time.Minute), nil // shortcut: unknown format, assume half an hour; the client asks again
}

// tokenHandler answers the App Service flavor of the managed-identity protocol, the one DefaultAzureCredential uses when
// IDENTITY_ENDPOINT and IDENTITY_HEADER are set: GET ?resource=<https URL>&api-version=... with X-IDENTITY-HEADER.
func tokenHandler(source TokenSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resource := r.URL.Query().Get("resource")
		if r.Method != http.MethodGet || r.Header.Get("X-IDENTITY-HEADER") != TokenHeader || !tokenResource.MatchString(resource) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		token, expires, err := source(r.Context(), strings.TrimSuffix(resource, "/")+"/.default")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"access_token": token, "expires_on": strconv.FormatInt(expires.Unix(), 10),
			"resource": resource, "token_type": "Bearer"})
	})
}

// ServeTokens serves tokens on a loopback address until ctx ends. The edge's gateway offers that address as a target, so the
// containers on the hub reach it like any other destination and the token never leaves the session.
func ServeTokens(ctx context.Context, address string, source TokenSource) error {
	host, _, err := net.SplitHostPort(address)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !ip.IsLoopback() {
		return errors.New("the token endpoint needs a literal loopback address and port")
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for tokens: %w", err)
	}
	server := &http.Server{Handler: tokenHandler(source), ReadHeaderTimeout: 5 * time.Second}
	context.AfterFunc(ctx, func() { server.Close() })
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
