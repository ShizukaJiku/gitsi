package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestBuildTrustStoreImportsOnlyCAFilesIntoTemporaryCopy(t *testing.T) {
	gatewayDir := t.TempDir()
	t.Setenv("GITSI_GATEWAY_DIR", gatewayDir)
	caDir := filepath.Join(gatewayDir, "proxy-ca")
	if err := os.Mkdir(caDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"z.crt", "a.pem", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(caDir, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(caDir, "directory.cer"), 0o700); err != nil {
		t.Fatal(err)
	}
	jdk := t.TempDir()
	original := filepath.Join(jdk, "lib", "security", "cacerts")
	if err := os.MkdirAll(filepath.Dir(original), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("original trust store"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(jdk, "bin", "keytool")
	if runtime.GOOS == "windows" {
		tool += ".exe"
	}
	keytoolFailure := errors.New("keytool unavailable")
	for _, fail := range []bool{false, true} {
		name := "imports and cleans up"
		if fail {
			name = "cleans up after import failure"
		}
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			var imported []string
			var copied string
			e := Engine{Work: work, Run: func(_ context.Context, dir string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if dir != work || len(args) != 11 || args[0] != tool || !slices.Equal(args[1:4], []string{"-importcert", "-noprompt", "-keystore"}) {
					t.Fatalf("keytool command in %s: %v", dir, args)
				}
				copied = args[4]
				if filepath.Dir(copied) != work || !strings.HasPrefix(filepath.Base(copied), "cacerts-") {
					t.Fatalf("keytool targeted %s", copied)
				}
				if got, err := os.ReadFile(copied); err != nil || string(got) != "original trust store" {
					t.Fatalf("trust store copy %q, %v", got, err)
				}
				imported = append(imported, filepath.Base(args[len(args)-1]))
				if fail {
					return nil, keytoolFailure
				}
				return nil, nil
			}}
			store, cleanup, err := e.javaTrustStore(t.Context(), jdk)
			defer cleanup()
			if fail {
				if store != "" || !errors.Is(err, keytoolFailure) || !slices.Equal(imported, []string{"a.pem"}) {
					t.Fatalf("failed import returned %q, %v; imported %v", store, err, imported)
				}
			} else {
				if err != nil || store != copied || !slices.Equal(imported, []string{"a.pem", "z.crt"}) {
					t.Fatalf("import returned %q, %v; imported %v", store, err, imported)
				}
				cleanup()
			}
			if _, err := os.Stat(copied); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary trust store not removed: %v", err)
			}
			if got, err := os.ReadFile(original); err != nil || string(got) != "original trust store" {
				t.Fatalf("original trust store changed: %q, %v", got, err)
			}
		})
	}
}
