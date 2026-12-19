package statuscmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// The probes run at once (each one costs an SSH login) and still print in their order.
func TestProbesRunAtOnceAndPrintInOrder(t *testing.T) {
	started := make(chan struct{}, 2)
	both := make(chan struct{})
	probe := func(text string) Probe {
		return Probe{Label: text, Roles: module.Hub, Run: func(context.Context, *module.Env) (string, any, error) {
			started <- struct{}{}
			select {
			case <-both:
				return text + " answered", nil, nil
			case <-time.After(5 * time.Second):
				return "", nil, errors.New("ran alone")
			}
		}}
	}
	go func() { <-started; <-started; close(both) }()
	cfg := config.Default()
	cfg.Role = config.RoleHub
	out := &bytes.Buffer{}
	env := &module.Env{Config: cfg, Stdout: out, Stderr: io.Discard}
	if err := (mod{probes: []Probe{probe("first"), probe("second")}}).run(context.Background(), env, nil); err != nil {
		t.Fatal(err)
	}
	a, b := strings.Index(out.String(), "first answered"), strings.Index(out.String(), "second answered")
	if a < 0 || b < a {
		t.Fatalf("%s", out)
	}
}
