package wstunnel

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// Token is an access service token: what lets a machine without a browser through the tunnel's access policy.
type Token struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// tokenFile is where the edge keeps its token, next to the configuration, readable only by the user (`setup tunnel-token`). It is
// not in config.json, which `gitsi config` prints.
const tokenFile = "tunnel-token.json"

// TokenPath is the token's file.
func TokenPath() (string, error) {
	p, err := config.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), tokenFile), nil
}

// Valid checks a token before it is saved or sent: both halves, no spaces or control characters (it goes in a header).
func (t Token) Valid() error {
	for name, v := range map[string]string{"client id": t.ClientID, "client secret": t.ClientSecret} {
		if v == "" {
			return fmt.Errorf("the token's %s is empty", name)
		}
		if len(v) > 512 || strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return fmt.Errorf("the token's %s is not valid: no spaces or control characters, at most 512 characters", name)
		}
	}
	return nil
}

// Header is the token as the upgrade request carries it.
func (t Token) Header() http.Header {
	return http.Header{headerClientID: {t.ClientID}, headerClientSecret: {t.ClientSecret}}
}

// LoadToken reads the edge's token: its file, or else the variables cloudflared reads (TUNNEL_SERVICE_TOKEN_ID and
// TUNNEL_SERVICE_TOKEN_SECRET). found is false when there is neither: a tunnel without an access policy needs none.
func LoadToken() (t Token, found bool, err error) {
	p, err := TokenPath()
	if err != nil {
		return Token{}, false, err
	}
	b, err := os.ReadFile(p)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &t); err != nil {
			return Token{}, false, fmt.Errorf("%s is not a valid token file: %w (save it again: gitsi setup tunnel-token)", p, err)
		}
		if err := t.Valid(); err != nil {
			return Token{}, false, fmt.Errorf("%s: %w (save it again: gitsi setup tunnel-token)", p, err)
		}
		return t, true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Token{}, false, err
	}
	t = Token{ClientID: os.Getenv("TUNNEL_SERVICE_TOKEN_ID"), ClientSecret: os.Getenv("TUNNEL_SERVICE_TOKEN_SECRET")}
	if t.ClientID == "" && t.ClientSecret == "" {
		return Token{}, false, nil
	}
	if err := t.Valid(); err != nil {
		return Token{}, false, fmt.Errorf("TUNNEL_SERVICE_TOKEN_ID and TUNNEL_SERVICE_TOKEN_SECRET: %w", err)
	}
	return t, true, nil
}
