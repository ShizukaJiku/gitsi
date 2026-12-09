package remote

// The hub operations for background jobs (docs/HUB-OPS.md). The hub's gitsi runs the scripts of jobs_hub.go with its own
// PowerShell: the edge sends none, only typed requests, and gets typed answers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// psRunner runs a script with the hub's own PowerShell and returns its stdout.
type psRunner func(ctx context.Context, script string) (string, error)

func localPS(ctx context.Context, script string) (string, error) {
	out, err := procx.Background(winps.Command(ctx, "-NoProfile", "-NonInteractive", "-Command", script)).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return string(out), err
}

// Arguments and answers of the jobs operations.
type (
	jobArgs struct {
		ID string `json:"id"`
	}
	logsArgs struct {
		ID     string `json:"id"`
		Offset int64  `json:"offset"` // negative: counted from the end
	}
	startArgs struct {
		ID      string `json:"id"`
		Cwd     string `json:"cwd,omitempty"`
		Command string `json:"command"`
	}
	startResult struct {
		ID       string `json:"id"`
		Existing bool   `json:"existing,omitempty"` // a job with this id was already started: nothing was started again
	}
	stopResult struct {
		Outcome string `json:"outcome"` // stopped | not-running | no-job
	}
)

// HubOps are the operations the hub serves for this module.
func (mod) HubOps() []module.HubOp { return hubOps(localPS) }

func hubOps(ps psRunner) []module.HubOp { return append(jobOps(ps), runOps(ps)...) }

// listJobs lists this hub's jobs with its own scripts.
func listJobs(ctx context.Context, env *module.Env, ps psRunner) ([]Job, error) {
	dir, err := hubJobsDir(ctx, env)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.FromSlash(dir)); os.IsNotExist(err) {
		return []Job{}, nil // the first job start creates the folder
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

func jobOps(ps psRunner) []module.HubOp {
	return []module.HubOp{
		{Name: "jobs.list", Feature: policy.Exec, Quick: true, Run: func(ctx context.Context, env *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
			return listJobs(ctx, env, ps)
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

// checkStart validates a start request as the edge did: the hub never trusts it did.
func checkStart(a startArgs) error {
	if err := checkID(a.ID); err != nil {
		return err
	}
	if a.Cwd != "" {
		if err := safe.Path("folder", a.Cwd); err != nil {
			return err
		}
	}
	if strings.TrimSpace(a.Command) == "" || len(a.Command) > maxCommandLen {
		return fmt.Errorf("the command is empty or longer than %d characters", maxCommandLen)
	}
	return nil
}

// invalid marks a validation failure as invalid-args.
func invalid(err error) error {
	if err == nil {
		return nil
	}
	return &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
}

// hubJobsDir is this hub's jobs folder, from its own layout.
func hubJobsDir(ctx context.Context, env *module.Env) (string, error) {
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return "", err
	}
	return lay.Jobs, safe.Path("jobs folder", lay.Jobs)
}

// Edge side.

func hubJobs(ctx context.Context, env *module.Env) ([]Job, error) {
	var jobs []Job
	return jobs, env.CallHub(ctx, "jobs.list", nil, &jobs, nil)
}

func hubLogs(ctx context.Context, env *module.Env, id string, offset int64) (logChunk, error) {
	var c logChunk
	return c, env.CallHub(ctx, "jobs.logs", logsArgs{ID: id, Offset: offset}, &c, nil)
}
