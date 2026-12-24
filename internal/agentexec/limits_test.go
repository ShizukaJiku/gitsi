package agentexec

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestValidateRules(t *testing.T) {
	for label, c := range map[string]struct {
		r    Request
		want string
	}{
		"a program":        {Request{Argv: []string{"whoami"}}, ""},
		"a script":         {Request{Shell: "sh", Script: "exit"}, ""},
		"negative timeout": {Request{Argv: []string{"a"}, TimeoutMS: -1}, "negative"},
		"argv and script":  {Request{Argv: []string{"a"}, Script: "b"}, "not both"},
		"argv and shell":   {Request{Argv: []string{"a"}, Shell: "sh"}, "not both"},
		"empty program":    {Request{Argv: []string{""}}, "program is empty"},
		"no command":       {Request{}, "no command"},
		"unknown shell":    {Request{Shell: "fish", Script: "x"}, "unknown shell"},
		"blank script":     {Request{Shell: "sh", Script: " \n\t "}, "script is empty"},
	} {
		err := c.r.Validate()
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", label, err)
		}
	}
}

// A request of exactly 256 KiB is taken; one byte more is refused with "too long".
func TestRequestSizeLimit(t *testing.T) {
	const limit = 256 << 10
	req := func(size int) Request {
		r := Request{Shell: "sh", Script: "x"}
		r.Script = strings.Repeat("x", size-len(`{"shell":"sh","script":""}`))
		return r
	}
	for size, tooLong := range map[int]bool{limit: false, limit + 1: true} {
		_, _, err := Run(context.Background(), t.TempDir(), "", req(size), nil)
		if err == nil || strings.Contains(err.Error(), "too long") != tooLong {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
}

// The audit log keeps 500 characters of a command.
func TestAuditedCommandIsCut(t *testing.T) {
	for length, cut := range map[int]bool{500: false, 501: true} {
		var detail string
		r := &Runner{Audit: func(_, d string) { detail = d }, Allowed: func() error { return errors.New("off") }}
		req := Request{Argv: []string{strings.Repeat("g", length)}}
		if got := len(req.String()); got != length {
			t.Fatalf("the test command shows as %d characters, not %d", got, length)
		}
		r.run(context.Background(), 1, req, func(Event) {})
		if strings.Contains(detail, "... (501 bytes, sha256=") != cut || !cut && len(detail) != len("#1 ")+length {
			t.Errorf("%d characters: audited %q", length, detail)
		}
	}
}

// What an edge says about itself is bounded on the hub.
func TestShortEdgeText(t *testing.T) {
	for length, want := range map[int]int{300: 300, 301: 300} {
		if got := len(short(strings.Repeat("e", length))); got != want {
			t.Errorf("%d characters: %d", length, got)
		}
	}
}

func TestALeavingRunnerRefusesCommands(t *testing.T) {
	r := &Runner{}
	if _, busy := r.begin(); busy != "" || r.Leave(false) {
		t.Fatalf("it left with a command running (%q)", busy)
	}
	if _, busy := r.begin(); busy != "" {
		t.Fatalf("a refused leave refuses commands: %s", busy)
	}
	r.end()
	r.end()
	if !r.Leave(false) {
		t.Fatal("it did not leave")
	}
	if _, busy := r.begin(); busy == "" {
		t.Fatal("a command started in a session that is leaving")
	}
}
