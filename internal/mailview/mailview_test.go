package mailview

import (
	"context"
	"slices"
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

// An edge admitted under a name that is not user@machine cannot be told apart: then nobody knows who shares the mailbox.
func TestMachinesAreUnknownWithAnOddEdgeName(t *testing.T) {
	for _, c := range []struct{ edges, want []string }{
		{[]string{"me@A", "me@B"}, []string{mailbox.Hub, "me@A", "me@B"}},
		{[]string{"me@A", "laptop"}, nil},
		{[]string{"me@A", mailbox.Hub}, nil},
	} {
		cfg := config.Default()
		for _, name := range c.edges {
			cfg.Edges = append(cfg.Edges, config.Edge{Name: name})
		}
		if got := Machines(cfg); !slices.Equal(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%q: %q, want %q", c.edges, got, c.want)
		}
	}
}

// An item for everyone stays until the retention while an edge that may not have taken it cannot be told apart.
func TestASharedItemStaysWhileAnEdgeIsUnknown(t *testing.T) {
	for odd, stays := range map[string]bool{"laptop": true, "": false} {
		home := t.TempDir()
		t.Setenv("USERPROFILE", home)
		t.Setenv("HOME", home)
		cfg := config.Default()
		cfg.Role, cfg.Mailbox.Shared = config.RoleHub, true
		cfg.Edges = []config.Edge{{Name: "me@A"}}
		if odd != "" {
			cfg.Edges = append(cfg.Edges, config.Edge{Name: odd})
		}
		if _, err := Store(cfg).AddFor(mailbox.Outbox, mailbox.Text, "", "a.txt", strings.NewReader("x"), "me@A", nil); err != nil {
			t.Fatal(err)
		}
		items, err := HubItems(cfg)
		if err != nil || len(items) != 1 {
			t.Fatalf("%+v %v", items, err)
		}
		if err := Taken(cfg, items[0]); err != nil {
			t.Fatal(err)
		}
		if left, err := Store(cfg).List(mailbox.Outbox); err != nil || (len(left) == 1) != stays {
			t.Errorf("odd edge %q: left %+v, %v", odd, left, err)
		}
	}
}

// The hub's own name is the hub too, as its alias is: an item for that name would wait for an edge that does not exist.
func TestTheNameOfTheHubIsTheHub(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	cfg := config.Default()
	cfg.Role = config.RoleHub
	for who, want := range map[string]string{Me(): mailbox.Hub, strings.ToUpper(Me()): mailbox.Hub, mailbox.Hub: mailbox.Hub, "me@A": "me@A"} {
		if got := Recipient(cfg, who); got != want {
			t.Errorf("%s: %q, want %q", who, got, want)
		}
	}
}
