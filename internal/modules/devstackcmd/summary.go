package devstackcmd

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// phaseOf maps an Apply stage to the visible phase row (label and the state stamped on success). shown is false for plumbing
// stages, which continue the current row (their detail still shows live) instead of adding a row of noise of their own.
func phaseOf(stage string) (label, state string, shown bool) {
	switch stage {
	case "validate":
		return "Resolve", "ready", true
	case "build":
		return "Build", "built", true
	case "infrastructure and jobs", "update infrastructure":
		return "Infra", "healthy", true
	case "services":
		return "Services", "healthy", true
	}
	return "", "", false
}

// stageProgress drives the Compose-style rows from the engine's Stage hook (local up). The remote path drives the same rows from
// the hub's stage events; both share phaseOf.
func stageProgress(steps *progress.Steps) func(string) func(*error) {
	return func(stage string) func(*error) {
		label, state, shown := phaseOf(stage)
		if shown {
			steps.Begin(label, state)
		}
		return func(err *error) {
			if shown && err != nil && *err != nil {
				steps.Fail()
			}
		}
	}
}

func upProgress(steps *progress.Steps, message string) {
	if text, live := strings.CutPrefix(message, "Now: "); live {
		steps.Detail(text)
		return
	}
	if strings.HasPrefix(message, "Infra ") || strings.HasPrefix(message, "Redeploying") || strings.HasPrefix(message, "Build ") || strings.HasPrefix(message, "Built ") || strings.HasPrefix(message, "Images: ") ||
		strings.HasPrefix(message, "Apply completed in ") || strings.HasPrefix(message, "Resolve completed in ") ||
		strings.HasPrefix(message, "Service ") || strings.HasPrefix(message, "Warning: ") {
		steps.Note(message)
		return
	}
	steps.Detail(message)
}

// printApplied writes what a deployment holds, grouped like Compose groups its output: what each piece is, the revision it
// runs and why it is there. How the pieces connect is `plan`'s job and what is wrong is `doctor`'s.
func printApplied(w io.Writer, p devstack.Plan, destinations map[string]string, usage *devstack.StackUsage) {
	sections := []struct {
		title string
		keep  func(devstack.Planned) bool
	}{
		{"Services", func(c devstack.Planned) bool { return c.Repo != "" && c.Kind != "job" }},
		{"Infrastructure", func(c devstack.Planned) bool {
			return c.Repo == "" && c.Kind != "job" && c.Kind != "remote" && c.Kind != "virtual"
		}},
		{"Jobs", func(c devstack.Planned) bool { return c.Kind == "job" }},
		{"Destinations", func(c devstack.Planned) bool { return c.Kind == "remote" || c.Kind == "virtual" }},
	}
	total := 0
	for _, c := range p.Components {
		if c.Kind != "virtual" {
			total++
		}
	}
	fmt.Fprintf(w, "%s (%s): %d components\n", p.Project, p.Environment, total)
	for _, section := range sections {
		var rows [][]string
		for _, c := range p.Components {
			if section.keep(c) {
				row := []string{c.Name, detail(p, c, destinations), why(c.Reasons)}
				if usage != nil && c.Compose != "" && c.Kind != "job" {
					row = slices.Insert(row, 2, used(usage.Components, c.Name))
				}
				rows = append(rows, row)
			}
		}
		writeSection(w, section.title, rows)
	}
	if usage != nil && usage.Containers > 0 {
		total, of := usage.Total(), ""
		if usage.DockerTotal > 0 {
			of = fmt.Sprintf(" of the %s Docker has (%d%%)", progress.Bytes(usage.DockerTotal), total.Memory*100/usage.DockerTotal)
		}
		fmt.Fprintf(w, "Using %s of memory%s and %.0f%% of a CPU in %d containers\n", progress.Bytes(total.Memory), of, total.CPU, usage.Containers)
	}
}

// used is the column with what a component's containers use now.
func used(components map[string]devstack.Usage, name string) string {
	u, running := components[name]
	if !running {
		return "not running"
	}
	return fmt.Sprintf("%s, %.1f%% CPU", progress.Bytes(u.Memory), u.CPU)
}

// printChanges writes the plan's first line and one row for each component that an up would touch.
func printChanges(w io.Writer, p devstack.Plan) {
	var rows [][]string
	for _, c := range p.Changes {
		if c.Action != "none" && c.Action != "keep" {
			rows = append(rows, []string{c.Component, c.Action, c.Reason})
		}
	}
	if len(p.Changes) == 0 {
		fmt.Fprintf(w, "%s (%s)\n", p.Project, p.Environment)
		return
	}
	fmt.Fprintf(w, "%s (%s): %d to change, %d unchanged\n", p.Project, p.Environment, len(rows), len(p.Changes)-len(rows))
	if len(rows) > 0 {
		writeSection(w, "Changes", rows)
	}
}

// detail is the middle column: the revision a service runs, the protocol and state of a destination, the action of the rest.
func detail(p devstack.Plan, c devstack.Planned, destinations map[string]string) string {
	switch {
	case c.Kind == "remote":
		text := "remote " + c.Protocol
		if c.Target != "" {
			text += " " + c.Target
		}
		if status, ok := destinations[c.Name]; ok {
			text += " (" + status + ")"
		}
		return text
	case c.Kind == "virtual":
		return "local"
	case c.Repo != "":
		v := p.ServiceSource(c)
		commit := progress.ShortCommit(v.Commit)
		text := commit
		if v.Branch != "" {
			text = v.Branch + "@" + commit
		}
		if v.Worktree != nil {
			text += " (local copy)"
			if v.From != nil {
				text += " from " + sourceLabel(*v.From)
			}
		}
		if v.DebugPort != 0 {
			text += fmt.Sprintf(" debug:%d", v.DebugPort)
		}
		return text
	case c.Kind == "job":
		return "ran"
	}
	return "started"
}

// why keeps the reason short: "selected", or the first thing that required it and how many more did.
func why(reasons []string) string {
	if slices.Contains(reasons, "selected") {
		return "selected"
	}
	return andMore(reasons, 1)
}
