package gatewaycmd

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestParsePositionalsContracts(t *testing.T) {
	for _, tc := range []struct {
		verb string
		pos  []string
		want gateway.Command
		bad  bool
	}{
		{verb: "up"},
		{verb: "down"},
		{verb: "status"},
		{verb: "logs"},
		{verb: "up", pos: []string{"extra"}, bad: true},
		{verb: "check", pos: []string{"api"}, want: gateway.Command{Name: "api"}},
		{verb: "check", pos: []string{"api", "db"}, bad: true},
		{verb: "switch", pos: []string{"api", "edge"}, want: gateway.Command{Name: "api", Profile: "edge"}},
		{verb: "switch", pos: []string{"api"}, bad: true},
		{verb: "profile", pos: []string{"set", "api", "local"}, want: gateway.Command{Action: "set", Name: "api", Profile: "local"}},
		{verb: "profile", pos: []string{"show", "api", "local"}, bad: true},
		{verb: "config", pos: []string{"validate"}, want: gateway.Command{Action: "validate"}},
		{verb: "connection", pos: []string{"list"}, want: gateway.Command{Action: "list"}},
		{verb: "listener", pos: []string{"list"}, want: gateway.Command{Action: "list"}},
		{verb: "target", pos: []string{"add", "db"}, want: gateway.Command{Action: "add", Name: "db"}},
		{verb: "edge", pos: []string{"LiSt", "ignored"}, bad: true},
		{verb: "revision", pos: []string{"show", "12"}, want: gateway.Command{Action: "show", Name: "12", Revision: 12}},
		{verb: "revision", pos: []string{"rollback", "0"}, bad: true},
		{verb: "revision", pos: []string{"show", "not-a-number"}, bad: true},
		{verb: "unknown", bad: true},
	} {
		t.Run(tc.verb+"/"+join(tc.pos), func(t *testing.T) {
			got := gateway.Command{Verb: tc.verb}
			err := parsePositionals(&got, tc.pos)
			if tc.bad {
				if err == nil {
					t.Fatalf("accepted positionals %v", tc.pos)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePositionals(%v) = %v", tc.pos, err)
			}
			if got.Action != tc.want.Action || got.Name != tc.want.Name || got.Profile != tc.want.Profile || got.Revision != tc.want.Revision {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func join(parts []string) string {
	if len(parts) == 0 {
		return "none"
	}
	return parts[0]
}
