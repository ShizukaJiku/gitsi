package devstackcmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// hubUnchecked is the subject of the warning that the hub's side is not in the report: it goes first, because it says how much the rest means.
const hubUnchecked = "hub not checked"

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
		if f.Subject == hubUnchecked {
			return -1
		}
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
func printDoctor(w io.Writer, project, profile string, findings []devstack.Finding, help map[string]string) {
	blockers, warnings := 0, 0
	for _, f := range findings {
		if f.Subject == hubUnchecked {
			fmt.Fprintf(w, "The hub was NOT checked, so up may find more problems there: %s\n", f.Message)
		}
	}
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
			var rows [][]string
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				subjects := strings.Join(slices.DeleteFunc(keys[key], func(s string) bool { return s == "" }), ", ")
				rows = append(rows, []string{key, subjects, help[key]}) // key, who needs it, what to put in it
			}
			for _, line := range columns(rows) {
				fmt.Fprintf(w, "    %s\n", line)
			}
		}
		for _, f := range others {
			fmt.Fprintf(w, "On the %s: %s\n", side, line(f))
		}
	}
	for _, f := range findings {
		if f.Level != "blocking" {
			warnings++
			if f.Subject == hubUnchecked {
				continue
			}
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
		printDoctor(env.Stdout, e.Manifest.Project, e.Env, findings, e.Manifest.KeyHelp(e.Env))
	}
	if devstack.Blocks(findings) {
		return &module.ExitError{Code: 1}
	}
	return nil
}

// edgeFindings is the preflight shared by `doctor` and `up` on an edge: this machine's values (and, with reach, the
// destinations) plus what the hub reports for the registered revision or, without one, for the manifest file bundle (empty: it is not asked).
// A hub that cannot answer is a warning, not a block.
func edgeFindings(ctx context.Context, env *module.Env, e *devstack.Engine, p devstack.Plan, req request, revision, bundle string, reach bool) []devstack.Finding {
	findings, roots := e.DiagnoseEdge(ctx, p, reach)
	e.CheckedRoots = roots
	if revision == "" && bundle == "" {
		return append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: hubUnchecked, Message: "a project given with --manifest is checked by the hub when `up` sends it"})
	}
	if revision == "" { // a copy for this question only, as in plan
		if err := policy.Check(env.Config.Policy, policy.Send); err != nil {
			return append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: hubUnchecked, Message: "the project was not sent to it: " + strings.TrimSpace(err.Error())})
		}
		item, err := sendBundle(ctx, env, bundle, e.Manifest, true)
		if err != nil {
			return append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: hubUnchecked, Message: "the project could not be sent to it: " + strings.TrimSpace(err.Error())})
		}
		req.Item = item
	}
	req.Verb, req.TLSNames, req.Authorities = "doctor", e.CheckedNames(p), roots
	var reply doctorReply
	if err := remote(ctx, env, req, &reply); err != nil {
		return append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: hubUnchecked, Message: "its checks could not run: " + strings.TrimSpace(err.Error())})
	}
	if revision == "" && !reply.Bundle { // it looked at the registered project, not at this one
		return append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: hubUnchecked, Message: "its gitsi is older and checks only registered projects (gitsi update there)"})
	}
	return otherEdges(ctx, env, p, req, e.Manifest.Project, append(reply.Findings, findings...))
}

// fixMode says how a run may correct what the report finds: on (--fix or --env-file), the values file to take them from, and
// ask: offer it when the input is a terminal (up does; doctor stays a report).
type fixMode struct {
	on, ask bool
	file    string
	// authorities is the file doctor writes the certificate authorities of the destinations to (-ca-out)
	authorities string
}

// writeAuthorities leaves in file, as PEM, the authorities the edge verified the destinations with: they are public data. It
// adds to a file already there: it may hold others, such as the public ones or those of another environment.
func writeAuthorities(file string, roots map[string][]byte) error {
	var text bytes.Buffer
	var seen []string
	if len(roots) == 0 {
		return errors.New("no authority to write: no destination was reached with a check that speaks TLS")
	}
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !bytes.HasPrefix(bytes.TrimSpace(old), []byte("-----BEGIN CERTIFICATE-----")) {
		return fmt.Errorf("%s exists and is not a file of certificates: name another one", file)
	}
	if text.Write(bytes.TrimSpace(old)); text.Len() > 0 {
		text.WriteByte('\n')
	}
	for block, rest := pem.Decode(old); block != nil; block, rest = pem.Decode(rest) {
		seen = append(seen, string(block.Bytes))
	}
	for _, name := range slices.Sorted(maps.Keys(roots)) {
		if slices.Contains(seen, string(roots[name])) {
			continue
		}
		seen = append(seen, string(roots[name]))
		if err := pem.Encode(&text, &pem.Block{Type: "CERTIFICATE", Bytes: roots[name]}); err != nil {
			return err
		}
	}
	return fsx.WriteFileAtomic(file, text.Bytes(), 0o644)
}

func interactive(env *module.Env) bool {
	f, ok := env.Stdin.(*os.File)
	return ok && isTerminal(f)
}

// fixValues corrects the values the findings say are missing or invalid, once: from a file (.env or JSON) when one is given or
// the person names one, taking only the keys it needs, and then asking for each one still missing. What the edge reads
// (addresses, TLS names, check paths) is typed in the open; what the hub reads is typed hidden; an empty answer skips the key.
// The hub is asked first; when it refuses, an edge still stores what itself reads and says so. It returns how many were stored.
func fixValues(ctx context.Context, env *module.Env, e devstack.Engine, edge bool, project, file string, findings []devstack.Finding) (int, error) {
	subjects := map[string][]string{}
	for _, f := range findings {
		if f.Level == "blocking" && f.Key != "" && !slices.Contains(subjects[f.Key], f.Subject) {
			subjects[f.Key] = append(subjects[f.Key], f.Subject)
		}
	}
	scope := e.Manifest.KeyScope(e.Env)
	needed := map[string]bool{}
	for key := range subjects {
		if edge || scope[key] != devstack.ScopeEdge {
			needed[key] = true
		} else {
			fmt.Fprintf(env.Stderr, "%s is read by the edge: set it from the edge.\n", key)
		}
	}
	in := bufio.NewReader(io.LimitReader(env.Stdin, 1<<20))
	values := map[string]string{}
	if file == "" && len(needed) > 0 && interactive(env) {
		file, _ = askValue(env.Stdin, in, env.Stderr, fmt.Sprintf("%d value(s) needed. File with them (.env or JSON), or Enter to type them one by one: ", len(needed)), false)
		file = strings.Trim(strings.TrimSpace(file), `"'`)
	}
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return 0, err
		}
		given, err := devstack.ParseValuesInput(raw)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
		for key := range needed {
			if value, ok := given[key]; ok && strings.TrimSpace(value) != "" {
				values[key] = value
			}
		}
		fmt.Fprintf(env.Stderr, "%d of %d value(s) taken from %s; the other keys in it are ignored.\n", len(values), len(needed), filepath.Base(file))
	}
	for _, key := range slices.Sorted(maps.Keys(needed)) {
		if _, done := values[key]; done {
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
	err := storeValues(ctx, env, e, edge, project, values)
	if err == nil || !edge {
		return len(values), err
	}
	// the hub refuses those of a project that is not registered there: this machine's are stored anyway, and the report goes on
	maps.DeleteFunc(values, func(key, _ string) bool { return scope[key] != devstack.ScopeEdge && scope[key] != devstack.ScopeBoth })
	if len(values) > 0 {
		if local := e.UpdateValues(true, values); local != nil {
			return 0, errors.Join(err, local)
		}
	}
	fmt.Fprintf(env.Stderr, "Only the %d value(s) of this machine are stored: %v\n", len(values), err)
	return len(values), nil
}

// checkEdge is the preflight `doctor` and `up` share on an edge. When the mode allows it, it fixes what is missing, stores it and
// checks once more, so `up` goes on when the answers were enough.
func checkEdge(ctx context.Context, env *module.Env, e *devstack.Engine, p devstack.Plan, req request, revision, bundle string, mode fixMode) ([]devstack.Finding, error) {
	findings := edgeFindings(ctx, env, e, p, req, revision, bundle, true)
	if !devstack.Blocks(findings) || !slices.ContainsFunc(findings, func(f devstack.Finding) bool { return f.Level == "blocking" && f.Key != "" }) {
		return findings, nil
	}
	mode.on = mode.on || mode.file != ""
	if !mode.on && mode.ask && interactive(env) {
		printDoctor(env.Stderr, req.Project, e.Env, doctorReport(findings, req.Project, e.Env), e.Manifest.KeyHelp(e.Env))
		answer, _ := askValue(env.Stdin, bufio.NewReader(env.Stdin), env.Stderr, "Fix the values now? [Y/n] ", false)
		mode.on = !strings.HasPrefix(strings.ToLower(strings.TrimSpace(answer)), "n")
	}
	if !mode.on {
		return findings, nil
	}
	n, err := fixValues(ctx, env, *e, true, req.Project, mode.file, findings)
	if err != nil || n == 0 {
		return findings, err
	}
	if err := e.LoadEdgeValues(); err != nil {
		return nil, err
	}
	return edgeFindings(ctx, env, e, p, req, revision, bundle, true), nil
}
