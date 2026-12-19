package watchcmd

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/config"
)

// Turning the policy off is how a user stops content from leaving: a session already running obeys it.
func TestPolicyOffStopsARunningSession(t *testing.T) {
	_, board := fakeDesktop(t, nil)
	env, out := clipHubEnv(t, true)
	var off atomic.Bool
	loadConfig = func() (*config.Config, error) {
		cfg := config.Default()
		cfg.Policy.AllowClip = !off.Load()
		return cfg, nil
	}
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	s.sharer.Send = func(context.Context, clip.Item, []byte) error { sent++; return nil }
	off.Store(true)
	time.Sleep(1100 * time.Millisecond) // the policy is read again at most once a second
	board.write(context.Background(), clipboard.Content{Kind: clipboard.Text, Text: "mine"})
	for range 2 {
		if err := s.sharer.Share(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte("theirs")
	it := clip.Item{ID: clip.NewID(), Kind: clip.KindText, Size: int64(len(data)), SHA256: clip.Sum(data), Time: time.Now()}
	if err := s.sharer.Receive(context.Background(), it, data); err != nil {
		t.Fatal(err)
	}
	if got, _ := board.read(context.Background()); sent != 0 || got.Text != "mine" {
		t.Fatalf("sent %d, clipboard %q", sent, got.Text)
	}
	if n := strings.Count(out.String(), "policy set clip on"); n != 1 {
		t.Fatalf("one line while it is off, not %d:\n%s", n, out)
	}
}
