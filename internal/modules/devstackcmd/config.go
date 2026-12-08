package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func configValues(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack config list|template|import", env.Stderr)
	filename := fs.String("manifest", "", "path to the versioned devstack YAML (default devstack.yml)")
	project := fs.String("project", "", "registered hub project name")
	profile := fs.String("env", "local", "manifest environment")
	inputFile := fs.String("file", "", "read import values from a UTF-8 JSON file")
	outputFile := fs.String("out", "", "write the missing-values template to a new file")
	var services selection
	fs.Var(&services, "service", "component or saved selection to list (repeatable)")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] != "list" && pos[0] != "template" && pos[0] != "import" {
		return errors.New("usage: gitsi devstack config list|template|import [--project name | --manifest path] [--env profile]")
	}
	if *inputFile != "" && pos[0] != "import" || *outputFile != "" && pos[0] != "template" {
		return errors.New("use --file with config import and --out with config template")
	}
	file, revision, err := selectManifest(ctx, env, *filename, *project)
	if err != nil {
		return err
	}
	run, dockerContext := devstack.Runner(devstack.Exec), "default"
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
	cfg, ok := manifest.Environments[*profile]
	if !ok {
		return fmt.Errorf("unknown environment %q", *profile)
	}
	edge := env.Config.Role == config.RoleEdge && manifest.Mode == "hub"
	work, err := workspace(env, manifest.Project, manifest.Mode == "hub" && !edge)
	if err != nil {
		return err
	}
	e := devstack.Engine{Manifest: manifest, Env: *profile, Work: work, Source: filepath.Dir(file), Run: run, DockerContext: dockerContext}
	if pos[0] == "import" {
		return importConfig(env, e, edge, *inputFile)
	}
	roots, err := manifest.Roots(services)
	if err != nil {
		return err
	}
	plan, err := e.Resolve(ctx, roots)
	if err != nil {
		return err
	}
	values := map[string]bool{}
	if edge {
		if err := e.LoadEdgeValues(); err != nil {
			return err
		}
		for _, item := range plan.Components {
			if target, ok := cfg.Targets[item.Name]; ok {
				for _, key := range e.TargetKeys(target) {
					values[key] = strings.TrimSpace(e.EdgeValue(key)) != ""
				}
			}
		}
	} else {
		if err := e.LoadPrivate(); err != nil {
			return err
		}
		for _, item := range plan.Components {
			for _, source := range item.Values {
				if key, required := strings.CutPrefix(source, "required:"); required {
					values[key] = strings.TrimSpace(e.Private[key]) != "" || strings.TrimSpace(os.Getenv(key)) != ""
				}
			}
		}
	}
	if pos[0] == "template" {
		return writeConfigTemplate(env, *outputFile, values)
	}
	if env.JSON {
		return env.PrintJSON(values)
	}
	var keys []string
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		label := "missing"
		if values[key] {
			label = "configured"
		}
		fmt.Fprintf(env.Stdout, "%s  %s\n", key, label)
	}
	return nil
}

func importConfig(env *module.Env, e devstack.Engine, edge bool, filename string) error {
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
	values, err := devstack.ParseValues(input)
	if err != nil {
		return err
	}
	if len(values) == 0 {
		return errors.New("provide a JSON object of private values with --file or on standard input")
	}
	if err := e.UpdateValues(edge, values); err != nil {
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

func writeConfigTemplate(env *module.Env, output string, configured map[string]bool) error {
	missing := make(map[string]*string)
	for key, present := range configured {
		if !present {
			missing[key] = nil
		}
	}
	if output == "" {
		return env.PrintJSON(missing)
	}
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	if err := errors.Join(encoder.Encode(missing), f.Close()); err != nil {
		return errors.Join(err, os.Remove(output))
	}
	return nil
}
