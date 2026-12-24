package devstackcmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

// The window that keeps the destinations open says once that gitsi was updated, and keeps them open.
func TestSuperviseSaysThatGitsiWasUpdated(t *testing.T) {
	old := replaced
	t.Cleanup(func() { replaced = old })
	updated := make(chan struct{})
	close(updated)
	replaced = func(context.Context) <-chan struct{} { return updated }
	watch := make(chan error)
	var stderr bytes.Buffer
	ended := make(chan error, 1)
	go func() {
		ended <- supervise(t.Context(), &module.Env{Stderr: &stderr}, request{Project: "shop", Environment: "dev"}, edgeGateway{watch: watch})
	}()
	watch <- nil
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	// the select may see the end first; a second look must never repeat the notice
	if n := strings.Count(stderr.String(), "gitsi was updated"); n > 1 || n == 1 && !strings.Contains(stderr.String(), "gitsi devstack connect --project shop --env dev") {
		t.Fatalf("%d notices:\n%s", n, &stderr)
	}
}
