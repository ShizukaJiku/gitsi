package provision

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
)

// waits are the names of what m can take, whether it is the hub or an edge.
func (h *hereTest) waits(m *herePC) (names []string) {
	h.Helper()
	m.as(func() {
		var items []mailbox.Item
		var err error
		if hub := h.peer(m); m.env.Config.Role == config.RoleHub {
			items, err = mailview.HubItems(m.env.Config)
		} else { // as the hub lists for an edge
			items, err = (&mailbox.Store{Root: filepath.FromSlash(hub.lay().Mailbox)}).List(mailbox.Outbox)
			items = slices.DeleteFunc(items, func(it mailbox.Item) bool { return hub.env.Config.Mailbox.Shared && !it.For(mailview.Me()) })
		}
		if err != nil {
			h.Fatal(err)
		}
		for _, it := range items {
			names = append(names, it.Name)
		}
	})
	slices.Sort(names)
	return names
}

func TestWhatWaitsIsForTheSameMachinesOnTheNewHub(t *testing.T) {
	const old, now, other = "ana@LAPTOP", "bob@PC", "carl@BOX"
	in := func(id string) mailbox.Item { return mailbox.Item{ID: id, Box: mailbox.Inbox} }
	out := func(id, from, to, taken string) mailbox.Item {
		return mailbox.Item{ID: id, Box: mailbox.Outbox, From: from, To: strings.Fields(to), TakenBy: strings.Fields(taken)}
	}
	for _, tc := range []struct {
		name           string
		shared, others bool
		items          []mailbox.Item
		want           string
	}{
		{"shared: for the hub that leaves", true, true, []mailbox.Item{in("a")}, "outbox a from= to=[ana@LAPTOP] taken=[]"},
		{"shared: for the new hub", true, true, []mailbox.Item{out("a", "", "BOB@pc", "")}, "outbox a from=ana@LAPTOP to=[hub] taken=[]"},
		{"shared: for everyone", true, true, []mailbox.Item{out("a", "", "", now)}, "outbox a from=ana@LAPTOP to=[] taken=[hub]"},
		{"shared: from the new hub", true, true, []mailbox.Item{out("a", now, "", "hub")}, "outbox a from= to=[] taken=[ana@LAPTOP]"},
		{"shared: between others", true, true, []mailbox.Item{out("a", other, "dan@X", "")}, "outbox a from=carl@BOX to=[dan@X] taken=[]"},
		{"shared: the same content both ways", true, true, []mailbox.Item{in("a"), out("a", "", other, "")}, "outbox a from=ana@LAPTOP to=[carl@BOX ana@LAPTOP] taken=[]"},
		{"shared: sent again to who had taken it", true, true, []mailbox.Item{in("a"), out("a", other, "", "hub")}, "outbox a from=carl@BOX to=[] taken=[]"},
		{"one edge: the boxes swap", false, false, []mailbox.Item{in("a"), out("a", "", "", ""), out("b", "", "", "")},
			"inbox a from= to=[] taken=[]; inbox b from= to=[] taken=[]; outbox a from= to=[ana@LAPTOP] taken=[]"},
		{"several edges, not shared: it stays for the others", false, true, []mailbox.Item{out("a", "", "", ""), out("b", "", now, "")},
			"outbox a from=ana@LAPTOP to=[] taken=[]; inbox b from= to=[] taken=[]"},
	} {
		var got []string
		for _, m := range readdressMail(tc.items, old, now, tc.shared, tc.others) {
			got = append(got, fmt.Sprintf("%s %s from=%s to=%v taken=%v", m.Box, m.ID, m.From, m.To, m.TakenBy))
		}
		if s := strings.Join(got, "; "); s != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, s, tc.want)
		}
	}
}

// A mailbox that is not shared, with one edge: each machine still finds what was for it, there and back.
func TestMoveHereSwapsTheBoxesOfAMailboxThatIsNotShared(t *testing.T) {
	h := newHereTest(t)
	h.laptop.as(func() {
		if err := h.laptop.env.Config.Update(func(c *config.Config) error { c.Mailbox.Shared = false; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	check := func() {
		t.Helper()
		if l, p := h.waits(h.laptop), h.waits(h.pc); !slices.Equal(l, []string{"for-the-hub"}) || !slices.Equal(p, []string{"for-an-edge"}) {
			t.Fatalf("the laptop finds %v, the pc %v", l, p)
		}
	}
	check()
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	check()
	h.greet(h.laptop)
	if err := h.laptop.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	check()
}
