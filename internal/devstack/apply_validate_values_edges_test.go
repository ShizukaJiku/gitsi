package devstack

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestValidateValuesReportsEffectiveComposeFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		config    []byte
		configErr error
		envErr    error
		want      string
	}{
		{name: "compose config command", configErr: errors.New("compose config failed"), want: "invalid effective Compose configuration"},
		{name: "malformed config response", config: []byte("not json"), want: "cannot read effective Compose variables"},
		{name: "environment resolution command", config: []byte(`{"services":{"api":{"environment":{}}}}`), envErr: errors.New("compose environment failed"), want: "could not resolve Compose values"},
		{name: "required value missing", config: []byte(`{"services":{"api":{"environment":{"TOKEN":" "}}}}`), want: "required variable TOKEN is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Engine{
				Env:    "local",
				Source: t.TempDir(),
				Manifest: Manifest{
					Project:      "demo",
					Compose:      map[string]Group{"app": {Files: []string{"compose.yml"}}},
					Components:   map[string]Component{"api": {Group: "app", Service: "api", Required: []string{"TOKEN"}}},
					Environments: map[string]Environment{"local": {}},
				},
			}
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if containsArgs(args, "--environment") {
					return nil, tc.envErr
				}
				return tc.config, tc.configErr
			}
			plan := Plan{Components: []Planned{{Name: "api", Compose: "app", Values: []string{"local.env"}}}}
			err := e.ValidateValues(t.Context(), plan)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateValues() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestComposeEnvironmentParsesAndTrimsLines(t *testing.T) {
	e := Engine{Env: "local", Source: t.TempDir(), Manifest: Manifest{
		Project: "demo", Compose: map[string]Group{"app": {Files: []string{"compose.yml"}}},
		Environments: map[string]Environment{"local": {}},
	}}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, _ ...string) ([]byte, error) {
		return []byte("TOKEN=secret\r\nINVALID\nEMPTY=\nTOKEN=updated\n"), nil
	}
	got, err := e.composeEnvironment(t.Context(), Component{Group: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if got["TOKEN"] != "updated" || got["EMPTY"] != "" {
		t.Fatalf("composeEnvironment() = %#v", got)
	}
}

func containsArgs(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}
