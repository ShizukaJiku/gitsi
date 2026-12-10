package devstack

import (
	"context"
	"io"
	"slices"
	"testing"
)

// The commands that start the services, and the ones that save the effective Compose files, run with the environment's private
// values: without them Compose uses the defaults of its files (a gateway that starts with an empty TLS directory).
func TestApplyPassesPrivateValuesToCompose(t *testing.T) {
	e := fixture(t)
	e.Manifest.Environments["local"] = Environment{Variables: map[string]string{"EBANK_TLS_DIR": "C:/tls-dir"}}
	var started, saved []string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--wait"):
			started = append(started, env["EBANK_TLS_DIR"])
		case slices.Contains(args, "config") && slices.Contains(args, "json") && !slices.Contains(args, "--no-interpolate"):
			saved = append(saved, env["EBANK_TLS_DIR"])
		}
		return run(ctx, dir, env, in, args...)
	}
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	for _, got := range append(slices.Clone(started), saved...) {
		if got != "C:/tls-dir" {
			t.Fatalf("a Compose command ran without the private values: started=%q saved=%q", started, saved)
		}
	}
	if len(started) == 0 {
		t.Fatal("no service was started")
	}
}
