package watchcmd

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestCacheFreshnessAndOnOpenSkipsFreshLists(t *testing.T) {
	var c cache[int]
	if !c.stale(time.Second) {
		t.Fatal("an unread cache should be stale")
	}
	c.at, c.val, c.err = time.Now(), 42, "old error"
	if c.stale(time.Hour) {
		t.Fatal("recently read cache should be fresh")
	}
	c.busy = true
	c.at = time.Time{}
	if c.stale(time.Nanosecond) {
		t.Fatal("a cache already being read should not start another read")
	}

	now := time.Now()
	s := &session{}
	s.mailbox.at, s.repos.at, s.bridge.at = now, now, now
	s.services.at, s.jobs.at, s.edges.at = now, now, now
	s.onOpen(context.Background()) // fresh snapshots need no environment or external commands
}

func TestBridgeRemotesDependOnRole(t *testing.T) {
	cfg := config.Default()
	cfg.RemoteName = "gitsi-hub"
	cfg.Role = config.RoleEdge
	s := &session{env: &module.Env{Config: cfg}}
	if got := s.bridgeRemotes(); !reflect.DeepEqual(got, []string{"gitsi-hub"}) {
		t.Fatalf("edge remotes = %v", got)
	}
	cfg.Role = config.RoleHub
	if got := s.bridgeRemotes(); !reflect.DeepEqual(got, []string{"gitsi-hub", "origin"}) {
		t.Fatalf("hub remotes = %v", got)
	}
}

func TestSyncAllRunsEveryFolderAndRefreshes(t *testing.T) {
	old := runSelf
	t.Cleanup(func() { runSelf = old })
	var dirs []string
	runSelf = func(_ context.Context, dir string, args ...string) (string, string, error) {
		dirs = append(dirs, dir+":"+strings.Join(args, " "))
		return "synced\n", "", nil
	}
	var out strings.Builder
	s := &session{out: &out}
	s.syncAll(context.Background(), []repoState{
		{Repo: "first", Path: "C:/repos/first", Remote: "hub"},
		{Repo: "second", Path: "C:/repos/second", Remote: "hub"},
	})
	if strings.Join(dirs, ",") != "C:/repos/first:repo sync,C:/repos/second:repo sync" {
		t.Fatalf("sync invocations = %v", dirs)
	}
	if strings.Count(out.String(), "tray: gitsi repo sync") != 2 {
		t.Fatalf("sync log = %q", out.String())
	}
}
