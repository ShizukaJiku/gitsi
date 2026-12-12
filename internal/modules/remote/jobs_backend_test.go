package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

// psRunner runs a script with the hub's own PowerShell and returns its stdout.
type psRunner func(ctx context.Context, script string) (string, error)

// listJobs lists jobs from this hub's local records.
func legacyListForTest(ctx context.Context, env *module.Env, ps psRunner) ([]Job, error) {
	dir, err := hubJobsDir(ctx, env)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.FromSlash(dir)); os.IsNotExist(err) {
		return []Job{}, nil // the first job start creates the folder
	}
	if ps == nil {
		return nativeList(dir)
	}
	out, err := ps(ctx, listScript(dir))
	jobs := parseJobs(out)
	if err != nil && jobs == nil {
		return nil, err // a job folder it could not read is skipped, as before; a hub that could not list is an error
	}
	if jobs == nil {
		jobs = []Job{}
	}
	return jobs, nil
}

func legacyOpsForTest(ps psRunner) []module.HubOp {
	return []module.HubOp{
		{Name: "jobs.list", Feature: policy.Exec, Quick: true, Run: func(ctx context.Context, env *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
			return legacyListForTest(ctx, env, ps)
		}},
		{Name: "jobs.logs", Feature: policy.Exec, Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a logsArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			dir, err := hubJobsDir(ctx, env)
			if err != nil {
				return nil, err
			}
			if err := invalid(checkID(a.ID)); err != nil {
				return nil, err
			}
			if ps == nil {
				return nativeLogs(filepath.Join(dir, a.ID), a.Offset)
			}
			out, err := ps(ctx, logsScript(dir, a.ID, a.Offset))
			if err != nil {
				return nil, err
			}
			return parseLogs(out)
		}},
		{Name: "jobs.stop", Feature: policy.Exec, Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a jobArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			dir, err := hubJobsDir(ctx, env)
			if err != nil {
				return nil, err
			}
			if err := invalid(checkID(a.ID)); err != nil {
				return nil, err
			}
			if ps == nil {
				return nativeStop(ctx, filepath.Join(dir, a.ID))
			}
			out, err := ps(ctx, stopScript(dir, a.ID))
			if err != nil {
				return nil, err
			}
			switch {
			case strings.Contains(out, "NOJOB"):
				return stopResult{"no-job"}, nil
			case strings.Contains(out, "STOPPED"):
				return stopResult{"stopped"}, nil
			}
			return stopResult{"not-running"}, nil
		}},
		{Name: "jobs.start", Feature: policy.Exec, Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a startArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			dir, err := hubJobsDir(ctx, env)
			if err != nil {
				return nil, err
			}
			if err := invalid(checkStart(a)); err != nil {
				return nil, err
			}
			// the edge's id names the job: a request repeated after its answer was lost finds the job, never starts a second one
			if _, err := os.Stat(filepath.Join(filepath.FromSlash(dir), a.ID)); err == nil {
				return startResult{ID: a.ID, Existing: true}, nil
			}
			if ps == nil {
				return nativeStart(dir, a)
			}
			out, err := ps(ctx, startScript(dir, a.ID, a.Cwd, a.Command))
			if err != nil {
				return nil, fmt.Errorf("could not start the job: %w %s", err, strings.TrimSpace(out))
			}
			if !strings.Contains(out, "STARTED|"+a.ID) {
				return nil, fmt.Errorf("could not start the job: %s", strings.TrimSpace(out))
			}
			return startResult{ID: a.ID}, nil
		}},
	}
}
