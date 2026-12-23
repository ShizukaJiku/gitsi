package watchcmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func followSession(t *testing.T) (*session, *bytes.Buffer, chan string, *config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Hub = config.Hub{Host: "192.0.2.5", User: "ana"}
	saved := *cfg
	old := loadConfig
	loadConfig = func() (*config.Config, error) { c := saved; return &c, nil }
	t.Cleanup(func() { loadConfig = old })
	var out bytes.Buffer
	why := make(chan string, 3)
	s := &session{env: &module.Env{Config: cfg, Stdout: &out, Stderr: &out}, out: &out}
	s.restart = func(w string) { why <- w }
	return s, &out, why, &saved
}

func TestWatchFollowsTheHubAndStartsAgain(t *testing.T) {
	s, out, why, _ := followSession(t)
	answer, fail := "", errors.New("it does not answer yet")
	s.env.Follow = func(_ context.Context, cfg *config.Config, _ error) (string, error) {
		if cfg == s.env.Config {
			t.Error("the configuration others are reading must not change")
		}
		return answer, fail
	}
	moved := &fault.Error{Kind: fault.NotConfigured, Err: &proto.RemoteError{Message: "it is pc now", Moved: []byte(`{}`)}}
	if fatal(moved) {
		t.Fatal("watch must go on trying until the new hub answers")
	}
	s.follow(t.Context(), moved)
	if len(why) != 0 || !strings.Contains(out.String(), "it does not answer yet") {
		t.Fatalf("restarts %d, output %q", len(why), out)
	}
	answer, fail = "pc", nil
	s.follow(t.Context(), moved)
	if got := <-why; got != "the hub is pc now" {
		t.Fatalf("%q", got)
	}
}

func TestWatchSeesThatACommandChangedTheHub(t *testing.T) {
	s, _, why, saved := followSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	s.watchHub(ctx, 5*time.Millisecond)
	if len(why) != 0 {
		t.Fatal("nothing changed")
	}
	saved.Hub.Host = "192.0.2.1"
	s.watchHub(t.Context(), 5*time.Millisecond)
	if got := <-why; got != "this machine's hub changed" {
		t.Fatalf("%q", got)
	}
}
