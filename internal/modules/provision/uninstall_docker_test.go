package provision

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestUninstallSwitchesAwayFromGitsiDockerContextBeforeRemovingIt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resetErr error
		want     []string
	}{
		{name: "reset and remove", want: []string{"context show", "context use default", "context rm -f " + dockercli.ContextName}},
		{name: "reset failed", resetErr: errors.New("context database unavailable"), want: []string{"context show", "context use default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home, cache := filepath.Join(root, "home"), filepath.Join(root, "cache")
			client := filepath.Join(cache, "gitsi", "docker", dockercli.Dir)
			if err := os.MkdirAll(client, 0o700); err != nil {
				t.Fatal(err)
			}
			var installed []string
			for _, f := range dockercli.Files[1:] {
				installed = append(installed, filepath.Join(home, ".docker", filepath.FromSlash(f.Rel)))
			}
			unrelated := filepath.Join(home, ".docker", "plugins", "user-plugin")
			for _, path := range append(slices.Clone(installed), unrelated) {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			cfg := config.Default()
			u := uninstaller{
				cfg: cfg, home: home, cache: cache, programData: filepath.Join(root, "pd"), sys: &uninstallSystem{},
				removeLogon:      func() error { return nil },
				removeCompletion: func(context.Context) error { return nil },
				docker: func(_ context.Context, binary string, args ...string) (string, error) {
					if binary != filepath.Join(client, "docker.exe") {
						t.Fatalf("unexpected Docker executable %q", binary)
					}
					call := strings.Join(args, " ")
					calls = append(calls, call)
					switch call {
					case "context show":
						return dockercli.ContextName + "\n", nil
					case "context use default":
						return "", tc.resetErr
					}
					return "", nil
				},
			}
			var out bytes.Buffer
			env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
			if err := u.run(t.Context(), env, false, true); !errors.Is(err, tc.resetErr) {
				t.Fatalf("uninstall returned %v, expected %v", err, tc.resetErr)
			}
			if !slices.Equal(calls, tc.want) {
				t.Fatalf("Docker calls %v, want %v", calls, tc.want)
			}
			for _, path := range installed {
				_, err := os.Stat(path)
				if tc.resetErr == nil && !errors.Is(err, os.ErrNotExist) || tc.resetErr != nil && err != nil {
					t.Fatalf("unexpected installed plugin state %q: %v", path, err)
				}
			}
			if _, err := os.Stat(unrelated); err != nil {
				t.Fatalf("an unrelated plugin was changed: %v", err)
			}
		})
	}
}
