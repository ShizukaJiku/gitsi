package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gitx"
)

type publicationGitFake func(context.Context, string, ...string) (string, string, error)

func (f publicationGitFake) run(ctx context.Context, dir string, args ...string) (string, string, error) {
	return f(ctx, dir, args...)
}

func fakePublicationGit(run publicationGitFake) *gitx.Git {
	return &gitx.Git{Dir: "work", Run: run.run}
}

func TestPublicationRemoteOutReportsTargetErrors(t *testing.T) {
	g := fakePublicationGit(func(context.Context, string, ...string) (string, string, error) {
		return "  result\n", "", nil
	})
	if got, err := remoteOut(context.Background(), g, "ls-remote", "origin"); err != nil || got != "result" {
		t.Fatalf("remoteOut = %q, %v", got, err)
	}
	g.Run = publicationGitFake(func(context.Context, string, ...string) (string, string, error) {
		return "partial", " permission denied \n", errors.New("exit status 128")
	}).run
	if got, err := remoteOut(context.Background(), g, "fetch", "origin"); got != "" || err == nil ||
		!strings.Contains(err.Error(), "git fetch") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("remote failure = %q, %v", got, err)
	}
}

func TestReadTargetHandlesEmptyUnknownAndFetchFailure(t *testing.T) {
	ctx := context.Background()
	noHeads := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
		if strings.Join(args, " ") != "ls-remote --symref origin HEAD refs/heads/*" {
			t.Fatalf("unexpected git command: %v", args)
		}
		return "", "", nil
	})
	got, err := readTarget(ctx, noHeads, "origin", "feature/x", "main")
	if err != nil || got.base != "" || got.def != "" {
		t.Fatalf("empty remote target = %+v, %v", got, err)
	}
	unknownDefault := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
		switch strings.Join(args, " ") {
		case "ls-remote --symref origin HEAD refs/heads/*":
			return "abc\trefs/heads/feature/x", "", nil
		case "config --get branch.feature/x.gitsi-base":
			return "", "", errors.New("not configured")
		default:
			t.Fatalf("unexpected git command: %v", args)
			return "", "", nil
		}
	})
	got, err = readTarget(ctx, unknownDefault, "origin", "feature/x", "")
	if err == nil || !strings.Contains(err.Error(), "does not say which its default branch is") {
		t.Fatalf("unknown default = %+v, %v", got, err)
	}
	fetchFailure := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "ls-remote":
			return "ref: refs/heads/main\tHEAD\nabc\trefs/heads/main\ndef\trefs/heads/feature/x", "", nil
		case len(args) > 0 && args[0] == "config":
			return "", "", errors.New("not configured")
		case len(args) > 0 && args[0] == "fetch":
			return "", "remote unavailable", errors.New("exit status 128")
		default:
			t.Fatalf("unexpected git command: %v", args)
			return "", "", nil
		}
	})
	got, err = readTarget(ctx, fetchFailure, "origin", "feature/x", "")
	if err == nil || !strings.Contains(err.Error(), "remote unavailable") || got.base != "main" {
		t.Fatalf("fetch failure = %+v, %v", got, err)
	}
}

func TestReadTargetChoosesTheClosestLongLivedBase(t *testing.T) {
	var fetched []string
	g := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
		switch args[0] {
		case "ls-remote":
			return "ref: refs/heads/main\tHEAD\n" +
				"aaa\trefs/heads/main\n" +
				"bbb\trefs/heads/development\n" +
				"ccc\trefs/heads/feature/x\n" +
				"ddd\trefs/heads/release/1", "", nil
		case "config":
			return "", "", errors.New("not configured")
		case "fetch":
			fetched = append([]string(nil), args...)
			return "", "", nil
		case "rev-list":
			if slices.Contains(args, "^refs/remotes/origin/main") {
				return "2", "", nil
			}
			if slices.Contains(args, "^refs/remotes/origin/development") {
				return "1", "", nil
			}
			return "3", "", nil
		case "rev-parse":
			switch args[len(args)-1] {
			case "refs/remotes/origin/development":
				return "base-commit", "", nil
			case "refs/remotes/origin/feature/x":
				return "branch-commit", "", nil
			}
		}
		t.Fatalf("unexpected git command: %v", args)
		return "", "", nil
	})
	got, err := readTarget(context.Background(), g, "origin", "feature/x", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.def != "main" || got.base != "development" || got.baseTip != "base-commit" || got.tip != "branch-commit" {
		t.Fatalf("target = %+v", got)
	}
	for _, branch := range []string{"main", "development", "feature/x", "release/1"} {
		if !slices.Contains(fetched, "+refs/heads/"+branch+":refs/remotes/origin/"+branch) {
			t.Errorf("fetch omitted long-lived/base ref %s: %v", branch, fetched)
		}
	}
}

func TestSquashMessageFormatsCommitMessagesAndReturnsGitErrors(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
	}{
		{"none", "", "feature/x"},
		{"one", "  Keep this message  \x00", "Keep this message"},
		{"many", "First title\nmore detail\x00Second\nbody\x00", "First title\n\n* First title\nmore detail\n\n* Second\nbody"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
				if len(args) == 0 || args[0] != "log" {
					t.Fatalf("unexpected git command: %v", args)
				}
				return tc.raw, "", nil
			})
			p := publication{g: g, head: "head", baseTip: "base", branch: "feature/x"}
			got, err := p.squashMessage(context.Background())
			if err != nil || got != tc.want {
				t.Fatalf("squashMessage = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	g := fakePublicationGit(func(context.Context, string, ...string) (string, string, error) {
		return "", "log failed", errors.New("exit status 1")
	})
	if _, err := (&publication{g: g}).squashMessage(context.Background()); err == nil || !strings.Contains(err.Error(), "log failed") {
		t.Fatalf("squash log failure = %v", err)
	}
}

type publicationExitError int

func (e publicationExitError) Error() string { return fmt.Sprintf("exit %d", e) }
func (e publicationExitError) ExitCode() int { return int(e) }

func TestPublicationMergeTreeClassifiesGitOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		out   string
		err   error
		want  string
		state mergeState
	}{
		{"clean", "tree\n", nil, "tree", mergeClean},
		{"conflict", "tree\nconflict details", publicationExitError(1), "tree", mergeConflict},
		{"unsupported", "", publicationExitError(129), "", mergeUnknown},
		{"empty conflict", "", publicationExitError(1), "", mergeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := fakePublicationGit(func(context.Context, string, ...string) (string, string, error) {
				return tc.out, "", tc.err
			})
			got, state := (&publication{g: g}).mergeTree(context.Background(), "base", "head")
			if got != tc.want || state != tc.state {
				t.Fatalf("mergeTree = %q, %v; want %q, %v", got, state, tc.want, tc.state)
			}
		})
	}
}

func TestPublicationSummaryReportsGitErrorsAndEmptyDiff(t *testing.T) {
	g := fakePublicationGit(func(_ context.Context, _ string, args ...string) (string, string, error) {
		switch args[0] {
		case "rev-list":
			return "first\nsecond", "", nil
		case "diff":
			return "", "", nil
		case "show":
			return "Alice <a@example.invalid>\nAlice <a@example.invalid>", "", nil
		default:
			t.Fatalf("unexpected git command: %v", args)
			return "", "", nil
		}
	})
	var out strings.Builder
	p := publication{g: g}
	if err := p.summary(context.Background(), &out, "PR", "base", "head"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PR:      2 commit(s), no changes", "Alice <a@example.invalid>: 2"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary misses %q: %s", want, out.String())
		}
	}
	g.Run = publicationGitFake(func(context.Context, string, ...string) (string, string, error) {
		return "", "rev-list failed", errors.New("exit status 128")
	}).run
	if err := p.summary(context.Background(), &out, "PR", "base", "head"); err == nil || !strings.Contains(err.Error(), "rev-list failed") {
		t.Fatalf("summary error = %v", err)
	}
}
