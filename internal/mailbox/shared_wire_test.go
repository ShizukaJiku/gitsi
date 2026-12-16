package mailbox_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func serve(t *testing.T, h *mailbox.Handler) *mailbox.Client {
	rw, _ := serveWith(t, h)
	return mailbox.NewClient(rw)
}

// Over the protocol, with the shared mailbox: what edge A sends reaches edge B and the hub, never A again; -to hub stays in the
// hub's inbox; an upload that is transport for a hub command (no Share) still goes to the inbox (#59, #48).
func TestSharedMailboxOverTheProtocol(t *testing.T) {
	st := &mailbox.Store{Root: t.TempDir()}
	everyone := func() []string { return []string{mailbox.Hub, "me@a", "me@b"} }
	edge := func(who string) *mailbox.Client {
		c := serve(t, &mailbox.Handler{Store: st, Shared: true, Everyone: everyone})
		c.Who = who
		return c
	}
	put := func(c *mailbox.Client, name, body string) mailbox.Item {
		t.Helper()
		it, err := mailbox.NewItem(mailbox.Text, name, strings.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Put(context.Background(), it, strings.NewReader(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	names := func(c *mailbox.Client) string {
		items, err := c.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.Name)
		}
		return strings.Join(out, ",")
	}

	a, b := edge("me@a"), edge("me@b")
	a.Share = true
	sent := put(a, "report.txt", "r")
	if got := names(a); got != "" {
		t.Fatalf("the sender lists what it sent: %q", got)
	}
	if got := names(b); got != "report.txt" {
		t.Fatalf("edge b lists %q", got)
	}
	if err := b.Delete(sent.ID); err != nil {
		t.Fatal(err)
	}
	if got := names(b); got != "" {
		t.Fatalf("edge b took it and still lists %q", got)
	}
	left, _ := st.List(mailbox.Outbox)
	if len(left) != 1 || !left[0].For(mailbox.Hub) {
		t.Fatalf("the hub has not taken it yet: %+v", left)
	}

	a.To = []string{mailbox.Hub}
	put(a, "log.txt", "l")
	if in, _ := st.List(mailbox.Inbox); len(in) != 1 || in[0].Name != "log.txt" {
		t.Fatalf("-to hub goes to the hub's inbox: %+v", in)
	}
	a.Share, a.To = false, nil
	put(a, "bundle.txt", "x")
	if in, _ := st.List(mailbox.Inbox); len(in) != 2 {
		t.Fatalf("an upload for a hub command goes to the inbox: %+v", in)
	}
}

// Without mailbox.shared, sending to a given machine says how to turn it on, and a plain send still goes to the hub.
func TestSendingToAMachineNeedsTheSharedMailbox(t *testing.T) {
	st := &mailbox.Store{Root: t.TempDir()}
	c := serve(t, &mailbox.Handler{Store: st})
	c.Who, c.Share, c.To = "me@a", true, []string{"me@b"}
	it, _ := mailbox.NewItem(mailbox.Text, "x.txt", strings.NewReader("x"), 1)
	if _, err := c.Put(context.Background(), it, strings.NewReader("x"), nil); err == nil || !strings.Contains(err.Error(), "mailbox.shared on") {
		t.Fatalf("got %v", err)
	}
	c = serve(t, &mailbox.Handler{Store: st})
	c.Who, c.Share = "me@a", true
	if _, err := c.Put(context.Background(), it, strings.NewReader("x"), nil); err != nil {
		t.Fatal(err)
	}
	if in, _ := st.List(mailbox.Inbox); len(in) != 1 {
		t.Fatalf("%+v", in)
	}
}
