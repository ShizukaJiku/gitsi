package drop

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func refuses(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want %q", name, err, want)
	}
}

// Options that contradict each other are refused on both roles instead of one being ignored.
func TestSendAndTakeRefusals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.m.clip = func(context.Context) (clipboard.Content, error) {
		return clipboard.Content{Kind: clipboard.Text, Text: "x"}, nil
	}
	for role, e := range map[string]*module.Env{"edge": r.edge, "hub": r.hubEnv} {
		refuses(t, role+" -clip with a path", r.m.send(ctx, e, []string{"-clip", "a.txt"}), "-clip does not combine")
		refuses(t, role+" -clip with -text", r.m.send(ctx, e, []string{"-clip", "-text", "y"}), "-clip does not combine")
		refuses(t, role+" -exclude with a text", r.m.send(ctx, e, []string{"-clip", "-exclude", "*.log"}), "only applies when")
	}
	store := &mailbox.Store{Root: mailboxRoot(r.hubEnv)}
	for _, name := range []string{"a", "b"} {
		if _, err := store.Add(mailbox.Inbox, mailbox.Text, name, strings.NewReader(name)); err != nil {
			t.Fatal(err)
		}
	}
	refuses(t, "-clip with two items", r.m.take(ctx, r.hubEnv, []string{"-clip"}), "copies a single item")
	r.hubEnv.Config.Mailbox.Shared = true
	refuses(t, "-to hub on the hub", checkRecipients(r.hubEnv.Config, []string{mailbox.Hub}), "this is the hub")
}

func TestSourceRefusals(t *testing.T) {
	var to toFlag
	refuses(t, "recipient", to.Set("../x"), "give hub, an alias or user@machine")
	refuses(t, "nothing to send", checkSendArgs(nil, nil, "", nil), "at least one path")
	dash := "-"
	_, err := sources(nil, &dash, "", strings.NewReader(""), archive.Options{})
	refuses(t, "empty stdin", err, "the text is empty")
	short, err := os.MkdirTemp("", "s") // a socket's path has little room
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	socket := filepath.Join(short, "sock")
	if listening, err := net.Listen("unix", socket); err != nil {
		t.Logf("no unix sockets here: %v", err)
	} else {
		defer listening.Close()
		_, err = sources([]string{socket}, nil, "", nil, archive.Options{})
		refuses(t, "a socket", err, "neither a file nor a folder")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = materialize(mailbox.Item{Kind: mailbox.File, Name: "a.txt"}, strings.NewReader("x"), dir, nil, 10)
	refuses(t, "over an existing file", err, "already exists; move it")
}
