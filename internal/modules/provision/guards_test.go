package provision

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func refuses(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want %q", name, err, want)
	}
}

// A block without its closing line would swallow everything after it: the file is left as it is.
func TestUnterminatedSSHBlockIsNotRemoved(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	content := blockStart + "\nHost gitsi-hub\nHost mine\n  User me\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	refuses(t, "block", removeSSHBlock(file), "no closing line")
	if b, _ := os.ReadFile(file); string(b) != content {
		t.Errorf("changed: %q", b)
	}
}

func TestHandoverRefusalsChangeNothing(t *testing.T) {
	f := newFinishTest(t)
	ctx := context.Background()
	f.sys.readErr = errors.New("denied")
	refuses(t, "rule unreadable", f.h.finish(ctx, false, true), "nothing was changed")
	f.isHub()
	f.sys.readErr = nil

	// the last copy fails and SSH cannot be started again: it must say the hub was not put back
	f.commit(f.lay.Repos, "api", "refs/heads/develop", "two")
	if err := f.move(false, true); err != nil {
		t.Fatal(err)
	}
	f.dest.failOp, f.sys.startErr = moveInstallOp, errors.New("the service does not start")
	refuses(t, "not restored", f.h.finish(ctx, false, true), "could not be put back")
}

func TestUndoAsksFirst(t *testing.T) {
	f := newFinishTest(t)
	if err := f.h.finish(context.Background(), false, true); err != nil {
		t.Fatal(err)
	}
	f.reload()
	refuses(t, "undo without a yes", f.h.undo(context.Background(), nil, false, false), "cancelled")
	if saved, err := config.Load(); err != nil || saved.Role != config.RoleEdge || f.sys.running {
		t.Errorf("something changed: %+v %v", saved, err)
	}
}

// A -dry-run of the handover must not go on to say (and audit) that it was done.
func TestHandoverDryRunClaimsNothing(t *testing.T) {
	f := newFinishTest(t)
	previous := dialHandoverHub
	t.Cleanup(func() { dialHandoverHub = previous })
	dialHandoverHub = func(context.Context, *module.Env, string, string, int, string, bool) (*newHub, error) {
		return f.hub, nil
	}
	run := func(undo bool) {
		t.Helper()
		f.out.Reset()
		if err := handoverCmd(context.Background(), f.env, "linux", func() bool { return true }, undo, true, true); err != nil {
			t.Fatalf("%v\n%s", err, f.out)
		}
		if strings.Contains(f.out.String(), "Done.") {
			t.Errorf("a dry run claims it was done:\n%s", f.out)
		}
	}
	run(false)
	if err := f.env.Config.Update(func(c *config.Config) error { c.Move.Aside = "hub-old"; return nil }); err != nil {
		t.Fatal(err)
	}
	f.env.Config.Role = config.RoleEdge
	run(true)
}

type answering struct {
	transport.Transport
	stdout string
}

func (a answering) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{Stdout: a.stdout}, nil
}

func TestKeyRotationRefusals(t *testing.T) {
	refuses(t, "login answer", transport.Login(context.Background(), answering{stdout: "welcome"}), "unexpected answer")
	env, out, home := cfgEnv(t, config.RoleEdge)
	key := filepath.Join(home, ".ssh", "gitsi_ed25519")
	env.Config.Hub.KeyFile = key
	_, err := RotateKey(context.Background(), KeyDeps{Out: out}, env.Config, KeyOptions{NewKey: key, OldKey: key, Retire: true})
	refuses(t, "key in use", err, "the key to retire is the one in use")
}

type unreadable struct{ System }

func (unreadable) ReadFile(path string) ([]byte, error) {
	if strings.HasSuffix(path, "authorized_keys") {
		return nil, fs.ErrPermission
	}
	return nil, fs.ErrNotExist
}

func TestSetupHubListAndRemoveRefusals(t *testing.T) {
	h := newTestHub(t)
	run := func(platform string, admin bool, sys System, args ...string) error {
		return hubEdgesWith(context.Background(), h.env, args, platform, func() bool { return admin }, sys)
	}
	h.env.Config.Role = config.RoleHub
	refuses(t, "platform", run("linux", true, h.sys, "ls"), "only available on a Windows hub")
	refuses(t, "ls with a name", run("windows", true, h.sys, "ls", "x"), "usage")
	refuses(t, "rm without a name", run("windows", true, h.sys, "rm"), "usage")
	refuses(t, "not administrator", run("windows", false, h.sys, "rm", "ana@pc"), "administrator")
	refuses(t, "unreadable keys", run("windows", true, unreadable{h.sys}, "rm", "ana@pc"), "could not read the authorized keys")
	h.env.Config.Role = config.RoleEdge
	refuses(t, "on an edge", run("windows", true, h.sys, "ls"), "not a hub")
}

func TestMoveAndConfigRefusals(t *testing.T) {
	env, _, _ := edgeEnv(t)
	move := func(args ...string) error { return setupMoveCmd(context.Background(), env, args) }
	refuses(t, "move on an edge", move("-host", "192.0.2.2", "-user", "ana"), "not a hub")
	refuses(t, "mailbox.shared on an edge", configCmd(context.Background(), env, []string{"set", "mailbox.shared", "on"}), "decided by the hub")
	env.Config.Role = config.RoleHub
	refuses(t, "no user", move("-host", "192.0.2.2"), "usage")
	refuses(t, "extra argument", move("-host", "192.0.2.2", "-user", "ana", "x"), "usage")
	refuses(t, "itself", move("-host", "127.0.0.1", "-user", "ana"), "is this machine")

	home := t.TempDir()
	lay := layout.ForHub(config.Default(), home)
	item, err := (&mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}).Add(mailbox.Inbox, mailbox.Text, "note.txt", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = installMoved(lay, places{}, installArgs{Item: item.ID}, true)
	refuses(t, "another item", err, "is not a move")
}
