package watchcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/workdirs"
)

func TestOnOpenRefreshesStaleEdgeLists(t *testing.T) {
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Policy.AllowTake, cfg.Policy.AllowServices, cfg.Policy.AllowExec = true, true, true
	oldRun, oldMailbox, oldLoad, oldDirs := runSelf, listMailbox, loadConfig, listWorkdirs
	t.Cleanup(func() { runSelf, listMailbox, loadConfig, listWorkdirs = oldRun, oldMailbox, oldLoad, oldDirs })
	var calls []string
	runSelf = func(_ context.Context, _ string, args ...string) (string, string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "[]", "", nil
	}
	listMailbox = func(context.Context, *config.Config, transport.Transport) ([]mailbox.Item, error) {
		calls = append(calls, "mailbox")
		return []mailbox.Item{}, nil
	}
	loadConfig = func() (*config.Config, error) { return cfg, nil }
	listWorkdirs = func() ([]workdirs.Dir, error) { return []workdirs.Dir{}, nil }

	s := &session{tray: true, env: &module.Env{Config: cfg}}
	s.onOpen(context.Background())
	for name, at := range map[string]time.Time{
		"mailbox": s.mailbox.at, "services": s.services.at, "jobs": s.jobs.at,
		"repos": s.repos.at, "bridge": s.bridge.at,
	} {
		if at.IsZero() {
			t.Errorf("stale %s cache was not refreshed", name)
		}
	}
	for _, want := range []string{"mailbox", "--json svc ls", "--json job ls", "--json repo list"} {
		found := false
		for _, got := range calls {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("onOpen did not refresh %s; calls=%v", want, calls)
		}
	}
}

func TestOnOpenRefreshesHubEdgeState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	watchDir := filepath.Join(home, ".gitsi", "watch")
	if err := os.MkdirAll(watchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	cfg.Home = filepath.ToSlash(filepath.Join(home, ".gitsi"))
	oldMailbox, oldLoad, oldDirs, oldRun := listMailbox, loadConfig, listWorkdirs, runSelf
	t.Cleanup(func() { listMailbox, loadConfig, listWorkdirs, runSelf = oldMailbox, oldLoad, oldDirs, oldRun })
	listMailbox = func(context.Context, *config.Config, transport.Transport) ([]mailbox.Item, error) { return nil, nil }
	loadConfig = func() (*config.Config, error) { return cfg, nil }
	listWorkdirs = func() ([]workdirs.Dir, error) { return nil, nil }
	runSelf = func(context.Context, string, ...string) (string, string, error) { return "[]", "", nil }

	s := &session{tray: true, env: &module.Env{Config: cfg}}
	s.onOpen(context.Background())
	if s.edges.at.IsZero() || s.edges.err != "" || len(s.edges.val) != 0 {
		t.Fatalf("hub edge state cache = at %v, error %q, value %+v", s.edges.at, s.edges.err, s.edges.val)
	}
}
