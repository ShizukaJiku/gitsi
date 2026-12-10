package devstackcmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// doctorReport adds to every finding the command that fixes it, and orders them as fixes: blocking before warnings, the
// hub's before the edge's (the hub is set up first), each group in the order found.
func doctorReport(findings []devstack.Finding, project, profile string) []devstack.Finding {
	out := slices.Clone(findings)
	for i := range out {
		f := &out[i]
		if f.Fix == "" && f.Key != "" {
			f.Fix = "gitsi devstack config set " + f.Key
			if project != "" {
				f.Fix += " --project " + project
			}
			f.Fix += " --env " + profile
		}
	}
	rank := func(f devstack.Finding) int {
		n := 0
		if f.Level != "blocking" {
			n += 2
		}
		if f.Side == "edge" {
			n++
		}
		return n
	}
	slices.SortStableFunc(out, func(a, b devstack.Finding) int { return rank(a) - rank(b) })
	return out
}

// printDoctor writes the report short: per machine, the values to set (one line per key, with who needs it, and the command
// once) and then the other problems one line each; warnings last.
func printDoctor(w io.Writer, project, profile string, findings []devstack.Finding) {
	blockers, warnings := 0, 0
	for _, side := range []string{"hub", "edge"} {
		keys := map[string][]string{}
		var others []devstack.Finding
		for _, f := range findings {
			if f.Side != side || f.Level != "blocking" {
				continue
			}
			if f.Key != "" {
				if !slices.Contains(keys[f.Key], f.Subject) {
					keys[f.Key] = append(keys[f.Key], f.Subject)
				}
			} else {
				others = append(others, f)
			}
		}
		blockers += len(keys) + len(others)
		if len(keys) > 0 {
			where := "run it on the edge"
			if side == "hub" {
				where = "run it on the edge or the hub"
			}
			fmt.Fprintf(w, "%d %s value(s) missing or invalid (%s):\n  gitsi devstack config set <KEY> --project %s --env %s\n", len(keys), side, where, project, profile)
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				fmt.Fprintf(w, "    %-40s %s\n", key, strings.Join(slices.DeleteFunc(keys[key], func(s string) bool { return s == "" }), ", "))
			}
		}
		for _, f := range others {
			fmt.Fprintf(w, "On the %s: %s\n", side, line(f))
		}
	}
	for _, f := range findings {
		if f.Level != "blocking" {
			warnings++
			fix := ""
			if f.Fix != "" {
				fix = " -> " + f.Fix + " (on the " + f.Side + ")"
			}
			fmt.Fprintf(w, "Warning: %s%s\n", line(f), fix)
		}
	}
	switch {
	case len(findings) == 0:
		fmt.Fprintf(w, "%s (%s): nothing found; up should start.\n", project, profile)
	case blockers == 0:
		fmt.Fprintf(w, "%s (%s): %d warning(s); up is not blocked.\n", project, profile, warnings)
	default:
		fmt.Fprintf(w, "%s (%s): %d problem(s) block up.\n", project, profile, blockers)
	}
}

func line(f devstack.Finding) string {
	if f.Subject != "" && !strings.HasPrefix(f.Message, f.Subject) {
		return f.Subject + ": " + f.Message
	}
	return f.Message
}

// doctor prints every problem found, never acting on any, and fails when one blocks `up`.
func doctor(env *module.Env, e devstack.Engine, findings []devstack.Finding, project string, jsonOutput bool) error {
	findings = doctorReport(findings, project, e.Env)
	if jsonOutput {
		if err := env.PrintJSON(map[string]any{"project": e.Manifest.Project, "environment": e.Env, "findings": findings, "blocking": devstack.Blocks(findings)}); err != nil {
			return err
		}
	} else {
		printDoctor(env.Stdout, e.Manifest.Project, e.Env, findings)
	}
	if devstack.Blocks(findings) {
		return &module.ExitError{Code: 1}
	}
	return nil
}

// edgeFindings is the preflight shared by `doctor` and `up` on an edge: this machine's values (and, with reach, the
// destinations) plus what the hub reports for the registered revision. A hub that cannot answer is a warning, not a block.
func edgeFindings(ctx context.Context, env *module.Env, e devstack.Engine, p devstack.Plan, req request, revision string, reach bool) []devstack.Finding {
	findings := e.DiagnoseEdge(ctx, p, reach)
	if revision == "" {
		return append(findings, devstack.Finding{Side: "hub", Level: "warning", Message: "the hub was not asked: a project given with --manifest is checked by the hub when `up` sends it"})
	}
	req.Verb = "doctor"
	var reply struct {
		Findings []devstack.Finding `json:"findings"`
	}
	if err := remote(ctx, env, req, &reply); err != nil {
		return append(findings, devstack.Finding{Side: "hub", Level: "warning", Message: "the hub's checks could not run: " + strings.TrimSpace(err.Error())})
	}
	return append(reply.Findings, findings...)
}

// fixValues asks, for each value the findings say is missing or invalid, for the value and stores it where it belongs (the hub's
// and the edge's go through storeValues, so the hub is asked first and a refusal writes nothing). What the edge reads (addresses,
// TLS names, check paths) is typed in the open; what the hub reads is typed hidden. An empty answer skips that key. It returns
// how many were stored.
func fixValues(ctx context.Context, env *module.Env, e devstack.Engine, edge bool, project string, findings []devstack.Finding) (int, error) {
	subjects := map[string][]string{}
	for _, f := range findings {
		if f.Level == "blocking" && f.Key != "" && !slices.Contains(subjects[f.Key], f.Subject) {
			subjects[f.Key] = append(subjects[f.Key], f.Subject)
		}
	}
	scope := e.Manifest.KeyScope(e.Env)
	in := bufio.NewReader(io.LimitReader(env.Stdin, 1<<20))
	values := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(subjects)) {
		if !edge && scope[key] == devstack.ScopeEdge {
			fmt.Fprintf(env.Stderr, "%s is read by the edge: set it from the edge.\n", key)
			continue
		}
		who := strings.Join(slices.DeleteFunc(slices.Clone(subjects[key]), func(s string) bool { return s == "" }), ", ")
		hidden := scope[key] != devstack.ScopeEdge
		kind := ""
		if hidden {
			kind = ", hidden"
		}
		value, err := askValue(env.Stdin, in, env.Stderr, fmt.Sprintf("%s (%s%s; empty to skip): ", key, who, kind), hidden)
		if err != nil {
			break
		}
		if strings.TrimSpace(value) != "" {
			values[key] = value
		}
	}
	if len(values) == 0 {
		return 0, nil
	}
	return len(values), storeValues(ctx, env, e, edge, project, values)
}

// checkEdge is the preflight `doctor` and `up` share on an edge. With fix it asks for what is missing, stores it and checks once
// more, so `up --fix` goes on when the answers were enough.
func checkEdge(ctx context.Context, env *module.Env, e *devstack.Engine, p devstack.Plan, req request, revision string, fix bool) ([]devstack.Finding, error) {
	findings := edgeFindings(ctx, env, *e, p, req, revision, true)
	if !fix || !devstack.Blocks(findings) {
		return findings, nil
	}
	n, err := fixValues(ctx, env, *e, true, req.Project, findings)
	if err != nil || n == 0 {
		return findings, err
	}
	if err := e.LoadEdgeValues(); err != nil {
		return nil, err
	}
	return edgeFindings(ctx, env, *e, p, req, revision, true), nil
}
