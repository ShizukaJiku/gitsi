package gateway

import (
	"strings"
	"testing"
)

func TestAdminRejectsInvalidCommandSelections(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  Command
		want string
	}{
		{name: "unknown verb", cmd: Command{Verb: "unknown"}, want: "unknown gateway command"},
		{name: "connection action", cmd: Command{Verb: "connection", Action: "show"}, want: "use connection list"},
		{name: "config action", cmd: Command{Verb: "config", Action: "unknown"}, want: "use config"},
		{name: "unknown revision", cmd: Command{Verb: "revision", Action: "show", Revision: 99}, want: "unknown configuration revision"},
		{name: "revision action", cmd: Command{Verb: "revision", Action: "unknown", Revision: 1}, want: "use revision"},
		{name: "listener name", cmd: Command{Verb: "listener", Action: "show", Name: "../api"}, want: "invalid listener name"},
		{name: "listener missing", cmd: Command{Verb: "listener", Action: "show", Name: "api"}, want: "unknown active listener"},
		{name: "listener action", cmd: Command{Verb: "listener", Action: "unknown", Name: "api"}, want: "use listener"},
		{name: "listener add fields", cmd: Command{Verb: "listener", Action: "add", Name: "api"}, want: "needs -port and -consumer"},
		{name: "profile action", cmd: Command{Verb: "profile", Action: "unknown"}, want: "use profile set"},
		{name: "profile missing listener", cmd: Command{Verb: "profile", Action: "set", Name: "api", Profile: "local", Address: "127.0.0.1:80"}, want: "unknown listener"},
		{name: "edge only on hub", cmd: Command{Verb: "edge", Action: "unknown", Name: "laptop"}, want: "use edge list"},
		{name: "invalid switch profile", cmd: Command{Verb: "switch", Name: "api", Profile: "unknown"}, want: "profile must be"},
		{name: "unknown check target", cmd: Command{Verb: "check", Name: "api", Profile: "local"}, want: "unknown gateway destination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &runtime{state: state{}.publish(empty())}
			if _, err := r.execute(tc.cmd); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("command returned %v, want %q", err, tc.want)
			}
		})
	}
}
