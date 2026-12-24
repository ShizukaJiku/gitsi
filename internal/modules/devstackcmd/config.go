package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

func configValues(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack config list|template|import|set|generated", env.Stderr)
	filename := fs.String("manifest", "", "path to the versioned devstack YAML (default devstack.yml)")
	project := fs.String("project", "", "registered hub project name")
	profile := fs.String("env", "local", "manifest environment")
	inputFile := fs.String("file", "", "read import values from a file: .env or JSON (UTF-8)")
	outputFile := fs.String("out", "", "write the missing-values template to a new file")
	format := fs.String("format", "json", "template format: json or env (a .env with each key's help as a comment)")
	var services selection
	fs.Var(&services, "service", "component or saved selection to list (repeatable)")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 || len(pos) != 1+btoi(pos[0] == "set") || !slices.Contains([]string{"list", "template", "import", "set", "generated"}, pos[0]) {
		return errors.New("usage: gitsi devstack config list|template|import|set KEY|generated [--project name | --manifest path] [--env profile]")
	}
	if *inputFile != "" && pos[0] != "import" || *outputFile != "" && pos[0] != "template" {
		return errors.New("use --file with config import and --out with config template")
	}
	if *format != "json" && (pos[0] != "template" || *format != "env") {
		return errors.New("--format applies to config template and is json or env")
	}
	file, revision, err := selectManifest(ctx, env, *filename, *project)
	if err != nil {
		return err
	}
	run, dockerContext := devstack.ExecOn(string(env.Config.Role)), "default"
	if env.Config.Role == config.RoleEdge && env.Transport != nil {
		if _, err := run(ctx, filepath.Dir(file), nil, nil, "docker", "compose", "version"); err != nil {
			run, dockerContext, err = prepareDocker(ctx, env)
			if err != nil {
				return err
			}
		}
	}
	manifest, err := devstack.Read(ctx, run, file)
	if err != nil {
		return err
	}
	if revision != "" && (manifest.Project != *project || manifest.Mode != "hub") {
		return errors.New("registered manifest does not match the selected hub project")
	}
	_, ok := manifest.Environments[*profile]
	if !ok {
		return fmt.Errorf("unknown environment %q", *profile)
	}
	edge := env.Config.Role == config.RoleEdge && manifest.Mode == "hub"
	work, err := workspace(env, manifest.Project, manifest.Mode == "hub" && !edge)
	if err != nil {
		return err
	}
	e := devstack.Engine{Manifest: manifest, Env: *profile, Work: work, Source: filepath.Dir(file), Run: run, DockerContext: dockerContext}
	if pos[0] == "generated" { // what the dependencies' bindings add to each Compose group in this environment
		all := e.Generated()
		if env.JSON {
			return env.PrintJSON(all)
		}
		if len(all) == 0 {
			fmt.Fprintln(env.Stdout, "No Compose override is generated for this environment.")
		}
		for _, group := range slices.Sorted(maps.Keys(all)) {
			fmt.Fprintf(env.Stdout, "# group %s\n%s", group, all[group])
		}
		return nil
	}
	if pos[0] == "import" {
		return importConfig(ctx, env, e, edge, *project, *inputFile)
	}
	if pos[0] == "set" {
		return setConfig(ctx, env, e, edge, *project, pos[1])
	}
	roots, err := manifest.Roots(services)
	if err != nil {
		return err
	}
	plan, err := e.Resolve(ctx, roots)
	if err != nil {
		return err
	}
	var values map[string]bool
	other := map[string]bool{} // the other machine's keys, read from the hub: states only, never values
	if edge {
		if err := e.LoadEdgeValues(); err != nil {
			return err
		}
		values = e.EdgeKeys(plan)
		if *project != "" && pos[0] == "list" {
			var reply struct {
				Keys map[string]bool `json:"keys"`
			}
			if err := remote(ctx, env, request{Verb: "config", Project: *project, Environment: *profile, Roots: roots}, &reply); err != nil {
				fmt.Fprintf(env.Stderr, "The hub's values could not be read (%v); only this machine's are listed.\n", err)
			}
			other = reply.Keys
		}
	} else {
		if err := e.LoadPrivate(); err != nil {
			return err
		}
		values = e.HubKeys(plan)
	}
	if pos[0] == "template" {
		return writeConfigTemplate(env, *outputFile, *format, values, manifest.KeyHelp(*profile))
	}
	if env.JSON {
		return env.PrintJSON(values)
	}
	own, far := "hub", "edge"
	if edge {
		own, far = far, own
	}
	scope := manifest.KeyScope(*profile)
	var rows [][]string
	for _, row := range []struct {
		side   string
		values map[string]bool
	}{{own, values}, {far, other}} {
		for _, key := range slices.Sorted(maps.Keys(row.values)) {
			label := "missing"
			if row.values[key] {
				label = "configured"
			}
			where := row.side
			if scope[key] == devstack.ScopeBoth {
				where += " (also needed on the " + map[string]string{"hub": "edge", "edge": "hub"}[row.side] + ")"
			}
			rows = append(rows, []string{key, label, where})
		}
	}
	for _, line := range columns(rows) {
		fmt.Fprintln(env.Stdout, line)
	}
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// setConfig stores one value read from the terminal without echo (or one line of a pipe): the value is never an argument, so it
// stays out of the shell history, the process list and the chat.
func setConfig(ctx context.Context, env *module.Env, e devstack.Engine, edge bool, project, key string) error {
	value, err := readSecret(env.Stdin, env.Stderr, "Value for "+key+" (hidden): ")
	if err != nil {
		return err
	}
	if strings.TrimSpace(value) == "" {
		return errors.New("the value is empty")
	}
	values := map[string]string{key: value}
	if err := storeValues(ctx, env, e, edge, project, values); err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(map[string]any{"project": e.Manifest.Project, "environment": e.Env, "key": key})
	}
	fmt.Fprintf(env.Stdout, "Stored %s for %s (%s).\n", key, e.Manifest.Project, e.Env)
	return nil
}

func importConfig(ctx context.Context, env *module.Env, e devstack.Engine, edge bool, project, filename string) error {
	in := env.Stdin
	if filename != "" {
		file, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer file.Close()
		in = file
	}
	const limit = 1 << 20
	input, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return err
	}
	if len(input) > limit {
		return errors.New("private JSON input exceeds 1 MiB")
	}
	values, err := devstack.ParseValuesInput(input)
	if err != nil {
		return err
	}
	if len(values) == 0 {
		return errors.New("provide a JSON object of private values with --file or on standard input")
	}
	if err := storeValues(ctx, env, e, edge, project, values); err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(struct {
			Project     string `json:"project"`
			Environment string `json:"environment"`
			Imported    int    `json:"imported"`
		}{e.Manifest.Project, e.Env, len(values)})
	}
	fmt.Fprintf(env.Stdout, "Imported %d private value(s) for %s (%s).\n", len(values), e.Manifest.Project, e.Env)
	return nil
}

// storeValues puts each value where it is read. On the hub (or a local project) that is this machine's store, and a key only
// the edge reads is refused. On an edge the keys the hub reads (and the ones no check names, which only Compose can use) go to
// the hub over the session the edge opens, and the rest stay here; the hub is asked first, so a refusal writes nothing anywhere.
func storeValues(ctx context.Context, env *module.Env, e devstack.Engine, edge bool, project string, values map[string]string) error {
	if !edge || e.Manifest.Mode != "hub" {
		if err := checkScope(e.Manifest, e.Env, edge, values); err != nil {
			return err
		}
		return e.UpdateValues(edge, values)
	}
	scope := e.Manifest.KeyScope(e.Env)
	toHub, local := map[string]string{}, map[string]string{}
	for key, value := range values {
		switch scope[key] {
		case devstack.ScopeEdge:
			local[key] = value
		case devstack.ScopeBoth:
			local[key], toHub[key] = value, value
		default:
			toHub[key] = value
		}
	}
	if len(toHub) > 0 {
		if project == "" {
			return errors.New("these values belong to the hub: use --project with the registered project name so Gitsi can send them there")
		}
		if err := policy.Check(env.Config.Policy, policy.Exec); err != nil {
			return err
		}
		_ = policy.Audit(env.Config.Policy, "devstack.setvalues", project+" "+strings.Join(slices.Sorted(maps.Keys(toHub)), ","))
		var reply struct {
			Stored int `json:"stored"`
		}
		if err := remote(ctx, env, request{Verb: "setvalues", Project: project, Environment: e.Env, Values: toHub}, &reply); err != nil {
			return fmt.Errorf("the hub did not store its values, nothing was written: %w", err)
		}
	}
	if len(local) > 0 {
		if err := e.UpdateValues(true, local); err != nil {
			return fmt.Errorf("the hub's values were stored but this machine's were not: %w", err)
		}
	}
	return nil
}

// checkScope refuses, before anything is written, a key that only the other machine reads: a half import never happens and a
// value never sits where nothing uses it. A key both sides read is stored here and the other side must get it too.
func checkScope(m devstack.Manifest, profile string, edge bool, values map[string]string) error {
	if m.Mode != "hub" {
		return nil
	}
	far, farName := devstack.ScopeEdge, "edge"
	if edge {
		far, farName = devstack.ScopeHub, "hub"
	}
	scope := m.KeyScope(profile)
	var wrong []string
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if scope[key] == far {
			wrong = append(wrong, key)
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("nothing imported: %s belong(s) to the %s: run `gitsi devstack config import` there", strings.Join(wrong, ", "), farName)
	}
	return nil
}

func writeConfigTemplate(env *module.Env, output, format string, configured map[string]bool, help map[string]string) error {
	if format == "env" {
		var b strings.Builder
		for _, key := range slices.Sorted(maps.Keys(configured)) {
			if configured[key] {
				continue
			}
			if h := help[key]; h != "" {
				fmt.Fprintf(&b, "# %s\n", h)
			}
			fmt.Fprintf(&b, "%s=\n", key)
		}
		return writeTemplate(env, output, []byte(b.String()))
	}
	missing := make(map[string]*string)
	for key, present := range configured {
		if !present {
			missing[key] = nil
		}
	}
	if output == "" {
		return env.PrintJSON(missing)
	}
	data, err := json.MarshalIndent(missing, "", "  ")
	if err != nil {
		return err
	}
	return writeTemplate(env, output, append(data, '\n'))
}

// writeTemplate writes a template to stdout, or to a new file (never overwriting one) when output names a path.
func writeTemplate(env *module.Env, output string, data []byte) error {
	if output == "" {
		_, err := env.Stdout.Write(data)
		return err
	}
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close(), os.Remove(output))
	}
	return f.Close()
}
