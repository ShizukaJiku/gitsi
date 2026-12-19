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

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// TokenHeader is the secret-less guard of the token endpoint: the managed-identity client sends IDENTITY_HEADER back in
// X-IDENTITY-HEADER, and the devstack sets it to this value. It keeps stray requests out; it is not a credential.
const TokenHeader = "gitsi"

var tokenResource = regexp.MustCompile(`^https://[A-Za-z0-9.-]+/?$`)

var runAzd = func(ctx context.Context, args ...string) ([]byte, error) {
	return procx.Background(exec.CommandContext(ctx, "azd", args...)).Output()
}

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
	out, err := runAzd(ctx, args...)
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

// TokenHandler answers the App Service flavor of the managed-identity protocol, the one DefaultAzureCredential uses when
// IDENTITY_ENDPOINT and IDENTITY_HEADER are set: GET ?resource=<https URL>&api-version=... with X-IDENTITY-HEADER.
func TokenHandler(source TokenSource) http.Handler {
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

// ServeHTTP serves handler on a loopback address until ctx ends. The edge's gateway offers that address as a target, so the
// containers on the hub reach it like any other destination and what it answers never leaves the session.
func ServeHTTP(ctx context.Context, address string, handler http.Handler) error {
	host, _, err := net.SplitHostPort(address)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !ip.IsLoopback() {
		return errors.New("a provider needs a literal loopback address and port")
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for a provider: %w", err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	context.AfterFunc(ctx, func() { server.Close() })
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// CommandHandler answers every GET with the standard output of argv, run without a shell. argv is the edge owner's own
// definition (config.json), never something the hub sent.
func CommandHandler(argv []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || len(argv) == 0 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		out, err := procx.Background(exec.CommandContext(ctx, argv[0], argv[1:]...)).Output()
		if err != nil {
			http.Error(w, "the provider command failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		w.Write(out)
	})
}
