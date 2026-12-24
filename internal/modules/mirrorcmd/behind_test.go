package mirrorcmd

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// A hub that changed machine with an older copy lacks what this edge had pushed: the next cycle pushes it again.
func TestSyncNoticesAHubThatFellBehind(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "main")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	old := r.bridgeRef("app", "refs/gitsi/mirror/main")
	tip := r.commit(work, "next")
	run(t, work, "push", "-q", "origin", "main")
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	run(t, filepath.Join(r.repos, "app.git"), "update-ref", "refs/gitsi/mirror/main", old)
	if _, err := machines.KeepMandate(machines.Mandate{Term: 2, Hub: machines.Machine{ID: strings.Repeat("a", 32)}}); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/main"); got != tip {
		t.Fatalf("the hub keeps %s, want %s\n%s", got, tip, r.out)
	}
	r.layouts = 0
	if err := r.do(syncCmd); err != nil || r.layouts != 0 {
		t.Fatalf("once read, a quiet cycle must not ask the hub again: %v, %d", err, r.layouts)
	}
}

// A branch deleted in the origin fails by itself: the repo's other branches go on.
func TestADeletedBranchDoesNotStopTheOthers(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "main", "feature/x")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main", "-branch", "feature/x"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	run(t, work, "push", "-q", "origin", "--delete", "feature/x")
	run(t, work, "checkout", "-q", "main")
	tip := r.commit(work, "next")
	run(t, work, "push", "-q", "origin", "main")
	err := r.do(syncCmd)
	if err == nil || !strings.Contains(r.out.String(), "gitsi mirror rm app -branch feature/x") {
		t.Fatalf("the missing branch must be told: %v\n%s", err, r.out)
	}
	if st := loadState(); st.get("app", "main").Error != "" || st.get("app", "feature/x").Error == "" {
		t.Fatalf("%+v", st)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/main"); got != tip {
		t.Fatalf("main stays at %s, want %s: %v\n%s", got, tip, err, r.out)
	}
}

// The cycle that hears of the new hub may be about one branch (devstack up): what the hub lacks of the others is noticed too.
func TestACycleOfOneBranchDoesNotHideTheOthersFromANewHub(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main", "develop")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main", "-branch", "develop"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	tip := r.bridgeRef("app", "refs/gitsi/mirror/develop")
	run(t, filepath.Join(r.repos, "app.git"), "update-ref", "-d", "refs/gitsi/mirror/develop")
	if _, err := machines.KeepMandate(machines.Mandate{Term: 2, Hub: machines.Machine{ID: strings.Repeat("a", 32)}}); err != nil {
		t.Fatal(err)
	}
	if err := r.do(func(ctx context.Context, env *module.Env, _ []string) error {
		if rr := syncRepo(ctx, config.MirrorRepo{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"main"}}, bridgeFor(env)); rr.Error != "" {
			return errors.New(rr.Error)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/develop"); got != tip {
		t.Fatalf("the hub keeps %q, want %s\n%s", got, tip, r.out)
	}
}
