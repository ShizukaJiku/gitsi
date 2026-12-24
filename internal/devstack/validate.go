package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// LoadPrivate reads environment values from the execution machine. Paths are never transferred.
func (e *Engine) LoadPrivate() error {
	env, err := e.environment()
	if err != nil {
		return err
	}
	e.Private = maps.Clone(env.Variables)
	if e.Private == nil {
		e.Private = map[string]string{}
	}
	if env.Private != "" {
		root, err := os.OpenRoot(e.Work)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer root.Close()
		raw, err := root.ReadFile(filepath.FromSlash(env.Private))
		if err == nil {
			private, err := ParseValues(raw)
			if err != nil {
				return fmt.Errorf("private values file %s: %w", env.Private, err)
			}
			maps.Copy(e.Private, private)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read private values file %s: %w", env.Private, err)
		}
	}
	return nil
}

// Check validates inputs without changing the running selection.
func (e Engine) Check(ctx context.Context, roots []string) error {
	e.traceCheck()
	e.report("Checking devstack configuration and build tools")
	check := func() error {
		started := time.Now()
		e.report("Loading private values for the selected environment")
		if err := e.LoadPrivate(); err != nil {
			return err
		}
		e.report("Resolving selected components and required dependencies")
		s, unread := e.Status()
		e := e.LeaveOut(s, roots)
		p, err := e.Resolve(ctx, roots)
		if err != nil {
			return err
		}
		if unread != nil {
			return unread
		}
		e.report(fmt.Sprintf("Resolved %d components in %s", len(p.Components), time.Since(started).Round(time.Millisecond)))
		old, err := e.forPlan(ctx, s.Applied, s.Source)
		if err != nil {
			return err
		}
		ownershipStarted := time.Now()
		e.report("Checking selected repositories and deployment ownership")
		if err := e.checkSelectionOwnership(ctx, p, old, s); err != nil {
			return err
		}
		e.report(fmt.Sprintf("Repository and deployment checks completed in %s", time.Since(ownershipStarted).Round(time.Millisecond)))
		preflightStarted := time.Now()
		e.report("Checking Docker, Compose and build tools")
		if err := e.preflight(ctx, p); err != nil {
			return err
		}
		e.report(fmt.Sprintf("Prerequisite checks completed in %s", time.Since(preflightStarted).Round(time.Millisecond)))
		return nil
	}
	if err := check(); err != nil {
		release, lockErr := lock(e.Work)
		if lockErr != nil {
			return errors.Join(err, lockErr)
		}
		defer release()
		s, stateErr := e.Status()
		if stateErr != nil {
			return errors.Join(err, stateErr)
		}
		return e.stateStage(&s, "validate", func() error { return err })
	}
	return nil
}

// ValidateValues verifies required inputs for the selected services using Compose's effective values.
func (e Engine) ValidateValues(ctx context.Context, p Plan) error {
	var problems []error
	if e.Manifest.Routing != nil {
		if _, err := e.routeConfig(p); err != nil {
			problems = append(problems, err)
		}
	}
	type serviceValues struct {
		Environment map[string]*string
	}
	type groupResult struct {
		model struct {
			Services map[string]serviceValues
		}
		runErr, decodeErr error
	}
	values := map[string]map[string]string{}
	selected := map[string][]string{}
	for _, item := range p.Components {
		if item.Compose != "" {
			c := e.Manifest.Components[item.Name]
			selected[c.Group] = append(selected[c.Group], c.Service)
		}
	}
	config := func(c Component, services []string) groupResult {
		out, err := e.compose(ctx, c, append([]string{"config", "--format", "json"}, services...)...)
		result := groupResult{runErr: err}
		if err == nil {
			result.decodeErr = json.Unmarshal(out, &result.model)
			if p.effectiveGroups != nil && len(services) == len(selected[c.Group]) {
				p.effectiveGroups[c.Group] = e.readEffectiveGroup(out)
			}
		}
		return result
	}
	groups := map[string]groupResult{}
	for _, item := range p.Components {
		if item.Compose == "" {
			continue
		}
		c := e.Manifest.Components[item.Name]
		sources := strings.Join(item.Values, ", ")
		result, ok := groups[c.Group]
		if !ok {
			result = config(c, selected[c.Group])
			groups[c.Group] = result
		}
		if result.runErr != nil && len(selected[c.Group]) > 1 {
			// Preserve the component-specific error on invalid configurations.
			result = config(c, []string{c.Service})
		}
		if result.runErr != nil {
			problems = append(problems, componentFailure(item.Name, fmt.Errorf("invalid effective Compose configuration of %s (sources: %s): %w",
				strings.Join(slices.Concat(e.Manifest.Compose[c.Group].Files, e.Manifest.Environments[e.Env].Overrides[c.Group]), ", "), sources, result.runErr)))
			continue
		}
		keys := slices.Concat(c.Required, e.Manifest.Environments[e.Env].Required[item.Name])
		if len(keys) == 0 {
			continue
		}
		if result.decodeErr != nil {
			problems = append(problems, componentFailure(item.Name, errors.New("cannot read effective Compose variables")))
			continue
		}
		effective := result.model.Services[c.Service].Environment
		for _, key := range keys {
			value := ""
			if entry, defined := effective[key]; defined {
				if entry != nil {
					value = *entry
				}
			} else {
				group, ok := values[c.Group]
				if !ok {
					var err error
					group, err = e.composeEnvironment(ctx, c)
					if err != nil {
						problems = append(problems, componentFailure(item.Name, fmt.Errorf("could not resolve Compose values (sources: %s): %w", sources, err)))
						break
					}
					values[c.Group] = group
				}
				value = group[key]
			}
			if strings.TrimSpace(value) == "" {
				problems = append(problems, componentFailure(item.Name, keyError(key, "required variable %s is missing (sources: %s)", key, sources)))
			}
		}
	}
	return errors.Join(problems...)
}

func (e Engine) composeEnvironment(ctx context.Context, c Component) (map[string]string, error) {
	out, err := e.compose(ctx, c, "config", "--environment")
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "="); ok {
			values[key] = value
		}
	}
	return values, nil
}

func (e Engine) preflight(ctx context.Context, p Plan) error {
	needsDocker := slices.ContainsFunc(p.Components, func(item Planned) bool { return item.Compose != "" })
	if needsDocker {
		if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "version", "--format", "{{.Server.Version}}")...); err != nil {
			return fmt.Errorf("docker engine is unavailable: %w", err)
		}
		if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "compose", "version")...); err != nil {
			return fmt.Errorf("docker compose is unavailable: %w", err)
		}
	}
	if err := e.validateTools(ctx, p); err != nil {
		return err
	}
	return e.ValidateValues(ctx, p)
}

func (e Engine) validateTools(ctx context.Context, p Plan) error {
	tools := map[string]string{}
	if len(p.Revisions) > 0 {
		tools["git"] = "repositories"
	}
	for _, step := range e.Manifest.Setup {
		for _, tool := range step.Tools {
			tools[tool] = "project setup"
		}
	}
	for _, item := range p.Components {
		if b := e.Manifest.Components[item.Name].Build; b != nil && item.Compose != "" {
			for _, tool := range b.Tools {
				tools[tool] = item.Name
			}
		}
	}
	var problems []error
	for _, tool := range sortedKeys(tools) {
		if _, err := exec.LookPath(tool); err != nil {
			problems = append(problems, fmt.Errorf("%s: %s", tools[tool], missingTool(tool, filepath.SplitList(os.Getenv("PATH")), exec.LookPath)))
		}
	}
	jdks := map[string]string{}
	for _, item := range p.Components {
		if b := e.Manifest.Components[item.Name].Build; b != nil && b.Maven != nil && item.Compose != "" {
			jdks[b.Maven.Java] = item.Name
		}
	}
	for _, version := range sortedKeys(jdks) {
		if problem := jdkProblem(version, e.runtimeEnv(), javaStarts); problem != "" {
			problems = append(problems, fmt.Errorf("%s: %s", jdks[version], problem))
		} else if mvn, err := exec.LookPath("mvn"); err == nil && tools["mvn"] != "" {
			// finding it is not enough: an installation can have parts this session cannot read
			env := e.runtimeEnv()
			key := toolCheckKey(mvn, version, env)
			if _, known := e.toolChecks()[key]; known {
				continue
			}
			if _, err := e.Run(ctx, e.Source, env, nil, mavenCommand(MavenImage{Java: version}, env, "-v")...); err != nil {
				problems = append(problems, fmt.Errorf("%s: %s", jdks[version], brokenTool("mvn", mvn, err)))
			} else {
				e.rememberTool(key)
			}
		}
	}
	return errors.Join(problems...)
}
