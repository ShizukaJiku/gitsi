package watchcmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

// stackRow is a devstack applied on the hub, as `gitsi --json devstack projects` lists it (a command of the hub).
type stackRow struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Requested   []string `json:"requested"`
	Registered  string   `json:"registration"` // without one its status cannot be read
}

// stackName is the shape of a project or environment name (they go back as arguments).
var stackName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *session) refreshStacks(ctx context.Context) {
	if !s.tray || !s.featureOn(policy.Exec) {
		return
	}
	s.stacks.load(func() ([]stackRow, string) {
		args := []string{"--json", "devstack", "projects"}
		if !s.isHub() {
			args = []string{"run", "gitsi --json devstack projects"} // run itself has no --json
		}
		var rows, ok []stackRow
		if reason := decodeSelf(ctx, &rows, args...); reason != "" {
			return nil, reason
		}
		for _, r := range rows {
			if r.Registered != "" && stackName.MatchString(r.Project) && stackName.MatchString(r.Environment) { // not applied: no environment
				ok = append(ok, r)
			}
		}
		return ok, ""
	})
	s.refresh()
}

// stacksMenu lists the devstacks applied on the hub; there is no entry without any.
func (s *session) stacksMenu(ctx context.Context) []desktop.MenuItem {
	rows, reason, at := s.stacks.get()
	if len(rows) == 0 || !s.featureOn(policy.Exec) {
		return nil
	}
	head := "On the hub, " + readAt(at)
	if reason != "" {
		head = "Could not read them again: " + menuText(reason, 60)
	}
	sub := []desktop.MenuItem{{Label: head, Disabled: true}}
	for _, r := range rows {
		sub = append(sub, desktop.MenuItem{Label: fmt.Sprintf("%s (%s)\t%d selected", r.Project, r.Environment, len(r.Requested)),
			Icon: desktop.GlyphEye, Action: func() { s.showStack(ctx, r) }})
	}
	sub = append(sub, desktop.MenuItem{}, desktop.MenuItem{Label: "Refresh", Icon: desktop.GlyphRefresh, Action: func() { s.refreshStacks(ctx) }})
	return []desktop.MenuItem{{Label: "Devstack", Icon: desktop.GlyphMonitor, Sub: sub}}
}

// showStack opens the stack's status as a text file: it is a table, too long and too wide for a dialog.
func (s *session) showStack(ctx context.Context, r stackRow) {
	actx, cancel := context.WithTimeout(ctx, listTimeout)
	out, errOut, err := runSelf(actx, "", "devstack", "status", "-project", r.Project, "-env", r.Environment)
	cancel()
	if err != nil {
		s.notify("gitsi: could not read the devstack", lastLine(errOut, err), true)
		return
	}
	p, err := logPath()
	if err == nil {
		p = filepath.Join(filepath.Dir(p), "devstack-status.txt") // the same file each time: nothing piles up
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
			err = os.WriteFile(p, []byte(out), 0o600)
		}
	}
	if err == nil {
		err = openFile(p)
	}
	if err != nil {
		s.notify("gitsi", "Could not show the devstack: "+err.Error(), true)
	}
}
