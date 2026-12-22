package devstack

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
)

// The effective Compose files are saved with the environment's private values, and the services start from those files: without
// the values Compose uses the defaults of its files (a gateway that starts with an empty TLS directory).
func TestApplyPassesPrivateValuesToCompose(t *testing.T) {
	e := fixture(t)
	e.Manifest.Environments["local"] = Environment{Variables: map[string]string{"SHOP_TLS_DIR": "C:/tls-dir"}}
	var started, saved []string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--wait"):
			started = append(started, strings.Join(args, " "))
		case slices.Contains(args, "config") && slices.Contains(args, "json") && !slices.Contains(args, "--no-interpolate"):
			saved = append(saved, env["SHOP_TLS_DIR"])
		}
		return run(ctx, dir, env, in, args...)
	}
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	if len(saved) == 0 || slices.ContainsFunc(saved, func(got string) bool { return got != "C:/tls-dir" }) {
		t.Fatalf("the effective files were saved without the private values: %q", saved)
	}
	if len(started) == 0 || slices.ContainsFunc(started, func(got string) bool { return !strings.Contains(got, "effective-") }) {
		t.Fatalf("every service must start from the saved files: %q", started)
	}
}

// The private value wins, an empty one is as if it were not there, and what doctor calls configured is what up reads.
func TestHubValueIsTheOneDoctorReports(t *testing.T) {
	const key = "GITSI_TEST_HUB_VALUE"
	for _, c := range []struct{ private, env, want string }{{"a", "b", "a"}, {"", "b", "b"}, {"", "", ""}, {" ", "b", " "}} {
		t.Setenv(key, c.env)
		e := Engine{Private: map[string]string{key: c.private}}
		if got := e.HubValue(key); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
		p := Plan{Components: []Planned{{Name: "api", Values: []string{"required:" + key}}}}
		if got := e.HubKeys(p)[key]; got != (strings.TrimSpace(c.want) != "") {
			t.Errorf("%+v: configured = %v", c, got)
		}
	}
}
