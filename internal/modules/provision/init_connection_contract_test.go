package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestSetupEdgeShowsPairingGuidanceForUnclassifiedOrAuthFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  transport.Result
		err  error
	}{
		{name: "unclassified error", err: errors.New("ssh failed")},
		{name: "authentication error", err: fault.New(fault.Auth, "key rejected", "register key")},
		{name: "no marker and stderr", res: transport.Result{Stderr: "remote command did not answer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, out, home := edgeEnv(t)
			key := filepath.Join(home, ".ssh", "gitsi_ed25519")
			if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(key, []byte("private"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(key+".pub", []byte(edPub+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			withScanner(t, scanner("", errors.New("scanner unavailable")))
			previous := initConnectionCheck
			initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
				return tc.res, tc.err
			}
			t.Cleanup(func() { initConnectionCheck = previous })

			if err := initCmd(context.Background(), env, []string{"-host", "hub.example", "-user", "edge"}); err != nil {
				t.Fatalf("setup should print pairing instructions for this failure: %v", err)
			}
			for _, want := range []string{"key still has to be registered", edPub, "gitsi setup hub -host hub.example -edge ", "repeat on this machine"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q:\n%s", want, out)
				}
			}
			if tc.err == nil && !strings.Contains(out.String(), tc.res.Stderr) {
				t.Errorf("stderr should be shown as detail:\n%s", out)
			}
		})
	}
}

func TestSetupEdgeReportsKeyGenerationFailure(t *testing.T) {
	env, _, _ := edgeEnv(t)
	// Resolving ssh-keygen against an empty PATH deterministically takes the failed-generation path.
	t.Setenv("PATH", t.TempDir())
	withScanner(t, scanner("", nil))
	err := initCmd(context.Background(), env, []string{"-host", "hub.example", "-user", "edge"})
	if err == nil || !strings.Contains(err.Error(), "could not create the key") {
		t.Fatalf("expected key generation failure, got %v", err)
	}
}

func TestSetupEdgeReturnsClassifiedConnectionFailure(t *testing.T) {
	env, _, home := edgeEnv(t)
	key := filepath.Join(home, ".ssh", "gitsi_ed25519")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	withScanner(t, scanner("", errors.New("scanner unavailable")))
	previous := initConnectionCheck
	initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
		return transport.Result{}, fault.New(fault.Unreachable, "hub is down", "check network")
	}
	t.Cleanup(func() { initConnectionCheck = previous })
	err := initCmd(context.Background(), env, []string{"-host", "hub.example", "-user", "edge"})
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.Unreachable {
		t.Fatalf("classified connection failure must be returned: %v", err)
	}
}
