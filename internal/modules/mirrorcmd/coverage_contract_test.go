package mirrorcmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mirror"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestMirrorHubHandlerAndCompletionContracts(t *testing.T) {
	env := &module.Env{Config: config.Default()}
	handler, caps := HubHandler(env)
	if len(caps) != 1 || caps[0] != mirror.Cap {
		t.Fatalf("mirror capabilities = %v", caps)
	}
	if h, ok := handler.(*mirror.Handler); !ok || !h.Handles(proto.KindMirror) {
		t.Fatalf("mirror handler = %#v", handler)
	}
	env.Config.Mirror.Repos = []config.MirrorRepo{{Name: "one"}, {Name: "two"}}
	if got := completeNames(context.Background(), env, nil); strings.Join(got, ",") != "one,two" {
		t.Fatalf("completeNames = %v", got)
	}
}

func TestMirrorPresentationHelpers(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"", ""}, {"1234567890", "1234567890"}, {"1234567890abcdef", "1234567890"},
	} {
		if got := short(tc.input); got != tc.want {
			t.Errorf("short(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
	if got := orDash(""); got != "-" {
		t.Fatalf("orDash(empty) = %q", got)
	}
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{time.Time{}, "never"},
		{now.Add(-30 * time.Second), "30 s ago"},
		{now.Add(-5 * time.Minute), "5 min ago"},
		{now.Add(-3 * time.Hour), "3 h ago"},
		{now.Add(-72 * time.Hour), "3 days ago"},
	} {
		if got := progress.Ago(now, tc.at); got != tc.want {
			t.Errorf("ago(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
}

func TestMirrorListEmptyAndArgumentErrors(t *testing.T) {
	r := newRig(t)
	if err := r.do(ls, "unexpected"); err == nil || !strings.Contains(err.Error(), "usage: gitsi mirror ls") {
		t.Fatalf("ls positional argument = %v", err)
	}
	if err := r.do(ls); err != nil || !strings.Contains(r.out.String(), "Nothing is mirrored") {
		t.Fatalf("empty ls = %v, %s", err, r.out)
	}
	r.env.JSON = true
	if err := r.do(ls); err != nil || strings.TrimSpace(r.out.String()) != "[]" {
		t.Fatalf("empty JSON ls = %v, %s", err, r.out)
	}
	if err := r.do(syncCmd); !errors.Is(err, errNothing) {
		t.Fatalf("sync with no configured mirrors = %v", err)
	}
}

func TestReportReturnsReachabilityWarningWithoutFailingTheCaller(t *testing.T) {
	r := newRig(t)
	old := dialHub
	dialHub = func(context.Context, *module.Env) (io.ReadWriter, func(), bool, error) {
		return nil, nil, false, errors.New("hub offline")
	}
	t.Cleanup(func() { dialHub = old })
	warning := report(context.Background(), r.env, state{}, time.Now())
	if !strings.Contains(warning, "hub offline") || !strings.Contains(warning, "not told about this cycle") {
		t.Fatalf("report warning = %q", warning)
	}
}

func TestRemoveUnknownBranchKeepsMirrorAndBridgeUntouched(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	before := r.bridgeRef("app", "refs/gitsi/mirror/main")
	err := r.do(rm, "app", "-branch", "missing")
	if err == nil || !strings.Contains(err.Error(), "does not follow the branch missing") {
		t.Fatalf("rm missing branch = %v", err)
	}
	if after := r.bridgeRef("app", "refs/gitsi/mirror/main"); after != before || len(r.env.Config.Mirror.Repos) != 1 {
		t.Fatalf("failed rm changed mirror state: bridge %q -> %q, config %+v", before, after, r.env.Config.Mirror.Repos)
	}
}
