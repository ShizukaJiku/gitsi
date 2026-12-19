package mirrorcmd

import (
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mirror"
)

// The hub judges a report's age by when it arrived, so a skewed edge clock gives neither negative ages nor a wrong STALE.
func TestHubLsUsesArrivalTime(t *testing.T) {
	r := newRig(t)
	r.env.Config.Role = config.RoleHub
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	prev := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = prev })
	for edge, skew := range map[string]time.Duration{"me@ahead": 5 * time.Minute, "me@behind": -40 * time.Minute} {
		rep := mirror.Report{Edge: edge, CheckedAt: at.Add(skew), ReceivedAt: at.Add(-time.Minute), Repos: []mirror.RepoState{{Name: "app",
			Branches: []mirror.BranchState{{Branch: "main", CheckedAt: at.Add(skew)}}}}}
		if err := hubStore(r.env.Config).Put(rep); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.do(ls); err != nil {
		t.Fatal(err)
	}
	if out := r.out.String(); strings.Contains(out, "STALE") || strings.Contains(out, "-") && strings.Contains(out, "-300 s") ||
		strings.Count(out, "last cycle 1 min ago") != 2 || !strings.Contains(out, "just now") {
		t.Fatal(out)
	}
}

// A cycle with nothing to push starts the same number of git processes however many branches it follows.
func TestQuietCycleCostDoesNotGrowWithBranches(t *testing.T) {
	calls := map[int]int{}
	for _, n := range []int{1, 3} {
		r := newRig(t)
		branches := []string{"main", "b2", "b3"}[:n]
		r.origin("app", branches...)
		args := []string{"app", "https://origin.test/app.git"}
		for _, b := range branches {
			args = append(args, "-branch", b)
		}
		if err := r.do(add, args...); err != nil {
			t.Fatal(err)
		}
		if err := r.do(syncCmd); err != nil {
			t.Fatalf("%v\n%s", err, r.out)
		}
		r.gitArgs = nil
		if err := r.do(syncCmd); err != nil {
			t.Fatal(err)
		}
		calls[n] = len(r.gitArgs)
	}
	if calls[1] != calls[3] {
		t.Fatalf("git calls in a quiet cycle grow with the branches: %v", calls)
	}
}
