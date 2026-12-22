package provision

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/wstunnel"
)

// The token is read from stdin, saved where tunnel-proxy reads it, never printed; an invalid one saves nothing; -remove deletes it.
func TestSetupTunnelTokenSavesAndRemoves(t *testing.T) {
	env, out, _ := edgeEnv(t)
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "")
	env.Stdin = strings.NewReader("abc.access\r\n0123-secret-abcdef\r\n")
	if err := tunnelTokenCmd(context.Background(), env, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out.String(), "0123-secret-abcdef") {
		t.Fatal("the secret must not be printed")
	}
	tok, found, err := wstunnel.LoadToken()
	if err != nil || !found || tok.ClientID != "abc.access" || tok.ClientSecret != "0123-secret-abcdef" {
		t.Fatalf("%+v %v %v", tok, found, err)
	}
	p, _ := wstunnel.TokenPath()
	env.Stdin = strings.NewReader("only-the-id\n")
	if err := tunnelTokenCmd(context.Background(), env, nil); err == nil || !strings.Contains(err.Error(), "nothing was saved") {
		t.Fatalf("half a token: %v", err)
	}
	if tok, _, _ := wstunnel.LoadToken(); tok.ClientSecret != "0123-secret-abcdef" {
		t.Fatal("a refused token must not replace the saved one")
	}
	if err := tunnelTokenCmd(context.Background(), env, []string{"-remove"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	if err := tunnelTokenCmd(context.Background(), env, []string{"-remove"}); err != nil {
		t.Fatalf("removing twice is fine: %v", err)
	}
	if err := tunnelTokenCmd(context.Background(), env, []string{"secret-as-argument"}); err == nil {
		t.Fatal("a token on the command line must be refused (it would stay in the shell's history)")
	}
}

// It is a credential: no other account may read it, whatever the folder lets in.
func TestTheTunnelTokenIsOnlyForItsOwner(t *testing.T) {
	env, _, _ := edgeEnv(t)
	p, err := wstunnel.TokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("icacls", filepath.Dir(p), "/grant", "*S-1-1-0:(OI)(CI)F").CombinedOutput(); err != nil { // Everyone
			t.Fatalf("%v: %s", err, out)
		}
	}
	env.Stdin = strings.NewReader("abc.access\n0123-secret-abcdef\n")
	if err := tunnelTokenCmd(context.Background(), env, nil); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%v %v", fi, err)
		}
		return
	}
	if out, err := exec.Command("icacls", p).CombinedOutput(); err != nil || strings.Contains(string(out), "(I)") {
		t.Fatalf("%v: it inherits permissions:\n%s", err, out)
	}
}
