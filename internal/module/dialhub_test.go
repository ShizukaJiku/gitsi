package module

import (
	"context"
	"errors"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// streamCounter is a hub that only counts the ssh sessions it is asked for, and refuses them.
type streamCounter struct {
	transport.Transport
	streams int
}

var errRefused = errors.New("ssh refused")

func (s *streamCounter) Stream(context.Context, string) (transport.Stream, error) {
	s.streams++
	return nil, errRefused
}

func TestDialHubPrefersTheCarrierOfWatch(t *testing.T) {
	tr := &streamCounter{}
	carried := &hubclient.Conn{Method: "watch"}
	var asked []string
	env := &Env{Config: config.Default(), Transport: tr, Sessions: func(_ context.Context, caps []string) (*hubclient.Conn, bool) {
		asked = caps
		return carried, true
	}}
	c, err := env.DialHub(context.Background(), "drop")
	if err != nil || c != carried || tr.streams != 0 || len(asked) != 1 || asked[0] != "drop" {
		t.Fatalf("conn %v, err %v, ssh sessions %d, caps %v", c, err, tr.streams, asked)
	}
}

func TestDialHubGoesThroughSSHWhenTheCarrierCannot(t *testing.T) {
	for name, sessions := range map[string]func(context.Context, []string) (*hubclient.Conn, bool){
		"no carrier": func(context.Context, []string) (*hubclient.Conn, bool) { return nil, false },
		"no watch":   nil,
	} {
		tr := &streamCounter{}
		env := &Env{Config: config.Default(), Transport: tr, Sessions: sessions}
		if _, err := env.DialHub(context.Background(), "drop"); err == nil || tr.streams == 0 {
			t.Errorf("%s: err %v, ssh sessions %d", name, err, tr.streams)
		}
	}
}

func TestDialHubWithoutAHubSaysHowToSetOneUp(t *testing.T) {
	env := &Env{Config: config.Default()}
	_, err := env.DialHub(context.Background(), "drop")
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.NotConfigured {
		t.Fatalf("err %v", err)
	}
}
