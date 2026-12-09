package mailview

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// The list has the gate `take` has: without the policy nothing is read, and an edge does not even connect.
func TestListNeedsTheTakePolicy(t *testing.T) {
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Policy.AllowTake = false
	if _, err := List(context.Background(), cfg, nil); err == nil {
		t.Fatal("without the take policy nothing may be read")
	}
}

// On the hub the list is the inbox in the hub's own folder, oldest first.
func TestListOnTheHubReadsTheInbox(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	cfg := config.Default()
	cfg.Role = config.RoleHub
	cfg.Policy.AllowTake = false // the hub reads its inbox whatever the policy says, as `take -list` does
	st := Store(cfg)
	for _, name := range []string{"a.txt", "b.txt"} {
		if _, err := st.Add(mailbox.Inbox, mailbox.Text, name, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	items, err := List(context.Background(), cfg, nil)
	if err != nil || len(items) != 2 {
		t.Fatalf("%v %v", items, err)
	}
}
