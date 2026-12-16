package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/par"
)

func TestLiveSetLine(t *testing.T) {
	l := newLiveSet(3, "built")
	if got := l.start("a"); got != "Now: 0/3 built, waiting a 0s" {
		t.Fatalf("got %q", got)
	}
	l.start("b")
	if got := l.finish("a"); got != "Now: 1/3 built, waiting b 0s" {
		t.Fatalf("got %q", got)
	}
	if got := l.finish("b"); got != "Now: 2/3 built" {
		t.Fatalf("got %q", got)
	}
}

func TestChangedParts(t *testing.T) {
	if got := changedParts(nil, map[string]string{"a": "1"}); got != " (nothing recorded to compare with)" {
		t.Fatalf("got %q", got)
	}
	got := changedParts(map[string]string{"a": "1", "b": "2", "gone": "x"}, map[string]string{"a": "1", "b": "3", "new": "y"})
	if got != ": b, gone, new" {
		t.Fatalf("got %q", got)
	}
}

func TestMavenSkipTestCompile(t *testing.T) {
	// the recipe's own hash must not change for the recipes that do not opt in
	if a, b := shortHash(MavenImage{Java: "17"}), shortHash(MavenImage{Java: "17", SkipTestCompile: true}); a == b {
		t.Fatal("the option must be part of the build identity")
	}
}

// Maven ignores a property it does not know: these are the names FileLockNamedLockFactory reads (Maven 3.9).
func TestMavenLocksUseTheNamesMavenReads(t *testing.T) {
	for _, name := range []string{"attempts=60", "sleepMillis=100", "deleteLockFiles=false"} {
		if !strings.Contains(mavenLocks, " -Daether.named.file-lock."+name) {
			t.Errorf("%s is missing: %s", name, mavenLocks)
		}
	}
}

func TestMavenTurnsDoNotHoldTheImageStep(t *testing.T) {
	var maven, docker, peak atomic.Int32
	bothInDocker := make(chan struct{})
	e := Engine{Work: t.TempDir(), buildSlots: make(chan struct{}, 1), Run: func(_ context.Context, dir string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "mvn") {
			peak.Store(max(peak.Load(), maven.Add(1)))
			defer maven.Add(-1)
			target := filepath.Join(dir, "target")
			return nil, errors.Join(os.MkdirAll(target, 0o700), os.WriteFile(filepath.Join(target, "app-1.0.jar"), nil, 0o600))
		}
		if docker.Add(1) == 2 {
			close(bothInDocker)
		}
		select { // the first image waits for the second: with one shared turn it would never come
		case <-bothInDocker:
			return nil, nil
		case <-time.After(10 * time.Second):
			return nil, errors.New("the image step held Maven's turn")
		}
	}}
	err := par.Each(t.Context(), 2, 2, func(ctx context.Context, _ int) error {
		return e.buildMaven(ctx, MavenImage{Java: "17"}, map[string]string{"GITSI_DEVSTACK_REPO": t.TempDir()}, nil)
	})
	if err != nil || peak.Load() != 1 {
		t.Fatalf("%v; Maven processes at once: %d", err, peak.Load())
	}
}

func TestMavenRetriesALostRepositoryLock(t *testing.T) {
	calls := 0
	e := Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "mvn") {
			if calls++; calls == 1 {
				return nil, errors.New("Could not open file channel for '.lock' after 5 attempts")
			}
		}
		return nil, nil
	}}
	// no jar is left in the empty folder, so the build ends there: what matters is that Maven ran again
	err := e.buildMaven(t.Context(), MavenImage{Java: "17"}, map[string]string{"GITSI_DEVSTACK_REPO": t.TempDir()}, nil)
	if calls != 2 || err == nil || strings.Contains(err.Error(), "file channel") {
		t.Fatalf("maven ran %d times, err=%v", calls, err)
	}
}
