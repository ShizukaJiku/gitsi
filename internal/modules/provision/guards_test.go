package provision

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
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
