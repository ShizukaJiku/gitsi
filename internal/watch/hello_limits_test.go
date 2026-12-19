package watch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

type deadWriter struct{}

func (deadWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// The only guard on what a paired edge makes the hub keep and show.
func TestHelloLimits(t *testing.T) {
	reactions := func(n int) []string { return strings.Split(strings.Repeat("r ", n-1)+"r", " ") }
	for label, c := range map[string]struct {
		req Request
		ok  bool
	}{
		"10 reactions": {Request{Reactions: reactions(10)}, true}, "11 reactions": {Request{Reactions: reactions(11)}, false},
		"80 characters": {Request{Version: strings.Repeat("1", 80)}, true}, "81 characters": {Request{Version: strings.Repeat("1", 81)}, false},
	} {
		c.req.Edge, c.req.User = "edge", "me"
		payload, err := json.Marshal(c.req)
		if err != nil {
			t.Fatal(err)
		}
		err = (&Handler{}).HandleSession(context.Background(), proto.Frame{Payload: payload}, nil, deadWriter{})
		if refused := err != nil && strings.Contains(err.Error(), "invalid Watch"); refused == c.ok {
			t.Errorf("%s: %v", label, err)
		}
	}
}
