package remote

import (
	"context"
	"fmt"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

// Jobs summarizes the hub's jobs, for `gitsi status`. Listing jobs is part of the exec feature: when it is off, it says so instead
// of querying.
func Jobs(ctx context.Context, env *module.Env) (string, any, error) {
	if !env.Config.Policy.AllowExec {
		return "(exec off: gitsi policy set exec on)", nil, nil
	}
	jobs, err := hubJobs(ctx, env)
	if err != nil {
		return "", nil, err
	}
	running, done := 0, 0
	for _, j := range jobs {
		if j.State == "running" {
			running++
		} else {
			done++
		}
	}
	data := map[string]int{"running": running, "finished": done}
	if len(jobs) == 0 {
		return "none", data, nil
	}
	var parts []string
	if running > 0 {
		parts = append(parts, fmt.Sprintf("%d running", running))
	}
	if done > 0 {
		parts = append(parts, fmt.Sprintf("%d finished", done))
	}
	return strings.Join(parts, ", ") + " (gitsi job ls)", data, nil
}
