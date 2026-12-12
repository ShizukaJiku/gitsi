package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func scenarioByName(t *testing.T, s *suite, name string) func() error {
	t.Helper()
	for _, c := range s.cases() {
		if c.name == name {
			return c.run
		}
	}
	t.Fatal("unknown scenario", name)
	return nil
}

// Fail each subprocess in turn, including later stages of multi-command checks.
// A failing step must abort that case and keep its diagnostic.
func TestScenarioErrors(t *testing.T) {
	cause := errors.New("injected command failure")
	for name, steps := range map[string]int{
		"deny-exec": 2, "enable-features": 4, "send-text": 2, "send-binary-and-folder": 4,
		"keep-copy": 2, "remove-copy": 2, "job-stop": 2, "job-json": 1, "service-tunnel": 1,
		"provider-register": 2, "provider-remove": 2, "share": 4, "clone": 1,
		"return-build-output": 1, "job-artifact": 3, "mirror-add": 3, "mirror-sync": 2, "mirror-remove": 2,
	} {
		t.Run(name, func(t *testing.T) {
			for fail := 1; fail <= steps; fail++ {
				count := 0
				s := suite{ctx: context.Background(), home: t.TempDir()}
				s.invoke = func(dir, bin string, code int, args ...string) (string, error) {
					count++
					if count == fail {
						return "", cause
					}
					return "Job abcdef12 in the background. exit code 0 gitsi-lab-42", nil
				}
				if err := scenarioByName(t, &s, name)(); !errors.Is(err, cause) || count != fail {
					t.Fatalf("step %d: %d calls, %v", fail, count, err)
				}
			}
		})
	}
}

func TestBadOutputs(t *testing.T) {
	for _, tc := range []struct{ name, out string }{
		{"deny-exec", "exec gitsi-lab-42"}, {"remove-copy", "reply.txt"}, {"job-start", "missing id"},
		{"job-reconnect", ""}, {"job-tail", "first last"}, {"job-json", "bad json"}, {"job-json", "[]"},
		{"provider-remove", "lab: echo lab"}, {"job-artifact", "Job with no id"}, {"mirror-remove", "replica"},
		{"pair", "invalid"}, {"update-check", "up to date"},
	} {
		s := suite{home: t.TempDir(), hub: peer{OS: "other", Host: "!"}}
		s.invoke = func(string, string, int, ...string) (string, error) { return tc.out, nil }
		if err := scenarioByName(t, &s, tc.name)(); err == nil {
			t.Errorf("%s accepted %q", tc.name, tc.out)
		}
	}
}

func TestFixtureErrors(t *testing.T) {
	for _, name := range []string{"share", "snapshot", "send-binary-and-folder", "watch-outbox"} {
		s := suite{ctx: context.Background(), home: filepath.Join(t.TempDir(), "blocked")}
		if err := os.WriteFile(s.home, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := scenarioByName(t, &s, name)(); err == nil {
			t.Error(name)
		}
	}
	for _, path := range []string{"tree/sub/note.txt", "payload.bin"} {
		s := suite{ctx: context.Background(), home: t.TempDir()}
		if err := os.MkdirAll(filepath.Join(s.home, path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := scenarioByName(t, &s, "send-binary-and-folder")(); err == nil {
			t.Error(path)
		}
	}
	s := suite{ctx: context.Background(), home: t.TempDir(), binary: "does-not-exist"}
	if err := scenarioByName(t, &s, "watch-outbox")(); err == nil {
		t.Fatal("missing binary")
	}
}

func TestWaitForEdges(t *testing.T) {
	root := t.TempDir()
	local := peer{OS: "windows"}
	others := []peer{local, {OS: "linux"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(waitForEdges(ctx, root, local, others), context.Canceled) {
		t.Fatal("missing edge ignored")
	}
	dir := filepath.Join(root, "hub-linux")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "done"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitForEdges(ctx, root, local, others); err != nil {
		t.Fatal(err)
	}
}
