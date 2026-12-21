package wstunnel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The token file comes first, then cloudflared's variables; neither means no token, which a tunnel without a policy does not need.
func TestLoadTokenFromTheFileOrTheEnvironment(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "")
	if p, err := TokenPath(); err == nil { // the profile is the process's: start and end without a token file
		os.Remove(p)
		t.Cleanup(func() { os.Remove(p) })
	}
	if _, found, err := LoadToken(); found || err != nil {
		t.Fatalf("nothing configured: %v %v", found, err)
	}
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "env.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "env-secret")
	if tok, found, err := LoadToken(); !found || err != nil || tok.ClientID != "env.access" {
		t.Fatalf("environment: %+v %v %v", tok, found, err)
	}
	p, err := TokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"client_id":"file.access","client_secret":"file-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, found, err := LoadToken(); !found || err != nil || tok.ClientID != "file.access" || tok.ClientSecret != "file-secret" {
		t.Fatalf("the file wins: %+v %v %v", tok, found, err)
	}
	if err := os.WriteFile(p, []byte(`{"client_id":"a b","client_secret":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadToken(); err == nil || !strings.Contains(err.Error(), "setup tunnel-token") {
		t.Fatalf("an invalid file says how to fix it: %v", err)
	}
}

func TestTokenValid(t *testing.T) {
	for _, tok := range []Token{{}, {ClientID: "a"}, {ClientID: "a b", ClientSecret: "c"}, {ClientID: "a", ClientSecret: "c\r\nX-Evil: 1"}, {ClientID: strings.Repeat("a", 513), ClientSecret: "c"}} {
		if tok.Valid() == nil {
			t.Errorf("%q must be refused", tok)
		}
	}
	if err := (Token{ClientID: "abc.access", ClientSecret: "0123abcdef"}).Valid(); err != nil {
		t.Error(err)
	}
}
