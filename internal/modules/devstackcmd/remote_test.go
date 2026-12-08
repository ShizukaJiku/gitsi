package devstackcmd

import (
	"context"
	"errors"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type replies []string

func (r *replies) Run(context.Context, string) (transport.Result, error) {
	reply := (*r)[0]
	*r = (*r)[1:]
	return transport.Result{Stdout: reply}, nil
}
func (*replies) Stream(context.Context, string) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (*replies) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

// A hub reply omits empty fields, so decoding it over an earlier one would report the earlier failure again.
func TestRemoteReplyDoesNotInheritTheEarlierOne(t *testing.T) {
	env := &module.Env{
		Quiet: true, Config: config.Default(),
		Transport: &replies{`{"stage":"build","failure":"boom","restoration":"restored"}`, `{}`},
		LayoutFn:  func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "C:/hub/gitsi.exe"}, nil },
	}
	var state devstack.State
	for _, verb := range []string{"recover", "up"} {
		if err := remote(t.Context(), env, request{Verb: verb}, &state); err != nil {
			t.Fatal(err)
		}
	}
	if state.Stage != "" || state.Failure != "" || state.Restoration != "" {
		t.Fatalf("stale: %q %q %q", state.Stage, state.Failure, state.Restoration)
	}
}
