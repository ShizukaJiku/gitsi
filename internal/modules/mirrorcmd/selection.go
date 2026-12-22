package mirrorcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/par"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// SyncSelection registers the selected origin branches and returns the commits confirmed on the hub.
func SyncSelection(ctx context.Context, env *module.Env, want []config.MirrorRepo) (map[string]string, error) {
	for _, repo := range want {
		if len(repo.Branches) != 1 {
			return nil, fmt.Errorf("%s: a devstack repository needs exactly one selected branch", repo.Name)
		}
	}
	started := time.Now()
	cfg := env.Config
	// one row with a counter; only what was synchronized or failed gets its own line (every repo with --verbose)
	steps := env.Progress().Steps()
	defer steps.Close()
	release, err := lockFor(ctx, lockWait, func(holder string) {
		steps.Note("Waiting for " + holder + ", which is synchronizing the mirrors")
		steps.Begin("Mirror lock", "free")
	})
	if err != nil {
		steps.Fail()
		return nil, err
	}
	defer release()
	current, err := config.Load()
	if err != nil {
		return nil, err
	}
	if _, err := merge(current.Mirror, want); err != nil { // refuse a conflicting selection before any network work
		return nil, err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	if err := safe.Path("repos", lay.Repos); err != nil {
		return nil, err
	}
	// the repos are independent: several at a time, each one opening its own SSH connections
	out := *env
	out.Stdout = &lockedWriter{w: env.Stdout}
	err = par.Each(ctx, syncParallel, len(want), func(ctx context.Context, n int) error {
		repo := want[n]
		i := find(current.Mirror, repo.Name)
		dir, err := localDir(repo.Name)
		if err != nil {
			return err
		}
		_, statErr := os.Stat(filepath.Join(dir, "HEAD"))
		if i < 0 || statErr != nil || slices.ContainsFunc(repo.Branches, func(b string) bool {
			return !slices.Contains(current.Mirror.Repos[i].Branches, b)
		}) {
			if err := prepare(ctx, &out, lay.Repos, repo); err != nil {
				return fmt.Errorf("%s: %w", repo.Name, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := register(current, want); err != nil {
		return nil, err
	}
	cfg.Mirror = current.Mirror
	st := loadState()
	results := make([]repoResult, len(want))
	tips := make([]string, len(want))
	steps.Begin("Mirrors", "verified")
	var done atomic.Int64
	syncErr := par.Each(ctx, syncParallel, len(want), func(ctx context.Context, n int) error {
		begin := time.Now()
		var err error
		results[n], tips[n], err = syncSelected(ctx, &out, lay.Repos, want[n])
		if ctx.Err() != nil && results[n].Error != "" {
			results[n] = repoResult{} // interrupted by another repo's failure: it did not fail
		}
		status := "failed"
		if err == nil {
			status = "up to date"
			if results[n].Branches[0].Changed {
				status = "synchronized"
			}
		}
		if status != "up to date" || env.Verbose {
			steps.Note(fmt.Sprintf("%-20s %s (%s)", want[n].Name, status, time.Since(begin).Round(time.Millisecond)))
		}
		steps.Detail(fmt.Sprintf("%d/%d %s", done.Add(1), len(want), want[n].Name))
		return err
	})
	// the state and the audit log are written from here only
	commits := map[string]string{}
	for n, repo := range want {
		if results[n].Name != "" {
			record(env, st, repo, results[n], now())
		}
		if tips[n] != "" {
			commits[repo.Name] = tips[n]
		}
	}
	if syncErr != nil {
		steps.Fail()
	}
	steps.Close()
	// saved and reported before a failure is returned: the other repos did reach the hub
	saveErr := st.save()
	if saveErr == nil {
		_ = report(ctx, env, st, now())
	}
	if err := errors.Join(syncErr, saveErr); err != nil {
		return nil, err
	}
	updated := 0
	for _, result := range results {
		if result.Branches[0].Changed {
			updated++
		}
	}
	fmt.Fprintf(env.Stdout, "%d repo(s) verified, %d repo(s) synchronized in %s (%d up to date)\n", len(want), updated, time.Since(started).Round(time.Millisecond), len(want)-updated)
	return commits, nil
}

// syncSelected brings one repo's branch from the origin to the hub and returns the commit the hub confirms.
func syncSelected(ctx context.Context, env *module.Env, reposDir string, repo config.MirrorRepo) (repoResult, string, error) {
	var none repoResult
	branch := repo.Branches[0]
	dir, err := localDir(repo.Name)
	if err != nil {
		return none, "", err
	}
	bridgeURL, err := bridgeFor(env)(ctx, repo.Name)
	if err != nil {
		return none, "", err
	}
	check, cancel := context.WithTimeout(ctx, perRepo)
	defer cancel()
	g := newGit(dir)
	remote, err := g.Out(check, "ls-remote", "--refs", bridgeURL, bridgeRef(branch))
	if err != nil {
		err = prepare(check, env, reposDir, repo)
		if err == nil {
			remote, err = g.Out(check, "ls-remote", "--refs", bridgeURL, bridgeRef(branch))
		}
	}
	if err == nil {
		fields := strings.Fields(remote)
		if len(fields) == 2 && fields[1] == bridgeRef(branch) {
			originRef := "refs/heads/" + branch
			args := append(slices.Clone(originConfig), "ls-remote", "--exit-code", "--refs", repo.URL, originRef)
			origin, originErr := g.Out(check, args...)
			tip := strings.Fields(origin)
			if originErr == nil && len(tip) == 2 && tip[1] == originRef && tip[0] == fields[0] {
				result := repoResult{Name: repo.Name, Branches: []branchResult{{Branch: branch, Tip: tip[0]}}}
				return result, tip[0], nil
			}
		}
		switch {
		case len(fields) == 0:
			// A rebuilt hub or a removed ref invalidates the edge's old push record.
			_, err = g.Out(check, "update-ref", "-d", pushedNS+branch)
		case len(fields) != 2 || fields[1] != bridgeRef(branch):
			err = fmt.Errorf("unexpected mirror ref")
		case fields[0] != ref(check, g, pushedNS+branch):
			// Another edge may have published since this machine last synchronized.
			_, err = g.Out(check, "fetch", "--no-tags", "--quiet", bridgeURL, "+"+bridgeRef(branch)+":"+seedNS+"mirror/"+branch)
			if err == nil {
				_, err = g.Out(check, "update-ref", pushedNS+branch, seedNS+"mirror/"+branch)
			}
		}
	}
	if err != nil {
		return none, "", fmt.Errorf("%s: could not confirm mirror branch %s on the hub: %w", repo.Name, branch, err)
	}
	result := syncRepo(ctx, repo, bridgeFor(env))
	if result.Error != "" {
		return result, "", fmt.Errorf("%s: mirror of %s failed: %s", repo.Name, strings.Join(repo.Branches, ", "), result.Error)
	}
	// recorded as a failure, without a commit nobody confirmed
	unconfirmed := func(why string) (repoResult, string, error) {
		return repoResult{Name: repo.Name, Error: why}, "", fmt.Errorf("%s: %s", repo.Name, why)
	}
	if len(result.Branches) != 1 || result.Branches[0].Tip == "" {
		return unconfirmed("expected one confirmed branch")
	}
	confirm, done := context.WithTimeout(ctx, perRepo)
	defer done()
	remote, err = g.Out(confirm, "ls-remote", "--refs", "--exit-code", bridgeURL, bridgeRef(branch))
	fields := strings.Fields(remote)
	if err != nil || len(fields) != 2 || fields[1] != bridgeRef(branch) || fields[0] != result.Branches[0].Tip {
		return unconfirmed("bridge did not confirm the synchronized branch " + branch)
	}
	return result, fields[0], nil
}

// syncParallel is how many repos travel at once: below sshd's limit of connections waiting to log in (10).
const syncParallel = 8

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
