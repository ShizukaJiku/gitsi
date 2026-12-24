package devstack

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/safe"
)

func filesOK(paths []string) error {
	for _, p := range paths {
		if !relative(p) {
			return fmt.Errorf("invalid project path %q", p)
		}
	}
	return nil
}

func (m Manifest) validate() error {
	if m.Version != 1 || !namePattern.MatchString(m.Project) ||
		(m.Mode != "local" && m.Mode != "hub") || len(m.Components) == 0 || len(m.Environments) == 0 {
		return errors.New("expected version 1, a project name, local or hub mode, components and environments")
	}
	if err := filesOK(m.Files); err != nil {
		return err
	}
	if m.Parallel < 0 || m.Parallel > 32 {
		return errors.New("parallel must be between 1 and 32, or absent")
	}
	for _, pattern := range m.FailurePatterns {
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("failure_patterns: %w", err)
		}
	}
	if err := m.validateCompose(); err != nil {
		return err
	}
	if err := m.validateRepositories(); err != nil {
		return err
	}
	if err := m.validateComponents(); err != nil {
		return err
	}
	if err := m.validateGroups(); err != nil {
		return err
	}
	if err := m.validateEnvironments(); err != nil {
		return err
	}
	return m.validateRouting()
}

// validateCompose checks the Compose groups and their files.
func (m Manifest) validateCompose() error {
	for name, group := range m.Compose {
		if !namePattern.MatchString(name) || len(group.Files) == 0 || (group.Name != "" && !namePattern.MatchString(group.Name)) {
			return fmt.Errorf("invalid Compose group %q", name)
		}
		if err := filesOK(slices.Concat(group.Files, group.Values)); err != nil {
			return err
		}
	}
	return nil
}

// validateRepositories checks the source repositories.
func (m Manifest) validateRepositories() error {
	for name, repo := range m.Repositories {
		if !namePattern.MatchString(name) || repo.Branch == "" || strings.HasPrefix(repo.Branch, "-") ||
			(m.Mode == "hub" && repo.Origin == "") || (repo.Path != "" && !relative(repo.Path)) {
			return fmt.Errorf("invalid repository %q", name)
		}
		if err := safe.Branch(repo.Branch); err != nil {
			return fmt.Errorf("repository %s: %w", name, err)
		}
		if m.Mode == "hub" {
			if err := safe.GitURL(repo.Origin); err != nil {
				return fmt.Errorf("repository %s: %w", name, err)
			}
		}
	}
	return nil
}

// validateComponents checks each component and that no Compose service is declared twice.
func (m Manifest) validateComponents() error {
	services := map[string]string{}
	for name, c := range m.Components {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("invalid component %q", name)
		}
		switch c.Kind {
		case "", "infra", "job", "service", "virtual":
		default:
			return fmt.Errorf("%s: unknown kind %q", name, c.Kind)
		}
		if c.Kind == "virtual" {
			if c.Service != "" || c.Group != "" || c.Repo != "" || c.Build != nil || c.Image != "" {
				return fmt.Errorf("%s: virtual components cannot declare runtime services", name)
			}
		} else if _, ok := m.Compose[c.Group]; !ok || !namePattern.MatchString(c.Service) {
			return fmt.Errorf("%s: requires a Compose group and service", name)
		} else {
			key := c.Group + "/" + c.Service
			if existing := services[key]; existing != "" {
				return fmt.Errorf("%s and %s both declare Compose service %s", existing, name, key)
			}
			services[key] = name
		}
		if c.ServedBy != "" {
			if c.Kind != "virtual" {
				return fmt.Errorf("%s: served_by is only for virtual destinations", name)
			}
			if c.ServedBy == name {
				return fmt.Errorf("%s: served_by cannot name itself", name)
			}
			if backing, ok := m.Components[c.ServedBy]; !ok || backing.Kind == "virtual" {
				return fmt.Errorf("%s: served_by %q must be a runtime component", name, c.ServedBy)
			}
		}
		if c.Repo != "" {
			if _, ok := m.Repositories[c.Repo]; !ok || c.Build == nil {
				return fmt.Errorf("%s: repository %q requires a build command", name, c.Repo)
			}
		}
		if c.Debug != "" && (c.Debug != "jvm" || c.Repo == "" || c.Kind != "" && c.Kind != "service") {
			return fmt.Errorf("%s: JVM debug requires a repository-backed service", name)
		}
		if c.Build != nil {
			if err := validateBuild(name, c); err != nil {
				return err
			}
		}
		for _, dep := range slices.Concat(c.Requires, c.Uses) {
			if _, ok := m.Components[dep]; !ok {
				return fmt.Errorf("%s: unknown dependency %q", name, dep)
			}
		}
		for _, dep := range c.StartsAfter {
			if !slices.Contains(c.Requires, dep) {
				return fmt.Errorf("%s: starts_after %q must also be in requires", name, dep)
			}
		}
		if err := m.validateReads(name, c); err != nil {
			return err
		}
		for _, key := range c.Required {
			if !variablePattern.MatchString(key) {
				return fmt.Errorf("%s: invalid required variable %q", name, key)
			}
		}
	}
	return nil
}

func (m Manifest) validateReads(name string, c Component) error {
	if len(c.Reads) > 0 && c.Repo == "" {
		return fmt.Errorf("%s: reads names files of its repository, and it has no repo", name)
	}
	if len(c.Reads) > 0 && m.Mode == "local" && m.Repositories[c.Repo].Path == "" {
		return fmt.Errorf("%s: reads needs a clone of %s in local mode: give the repository its path", name, c.Repo)
	}
	if err := filesOK(c.Reads); err != nil {
		return fmt.Errorf("%s: reads: %w", name, err)
	}
	return nil
}

// validateBuild checks the build recipe of a component.
func validateBuild(name string, c Component) error {
	b := c.Build
	native := b.Maven != nil || b.Docker != nil
	if c.Image == "" || native == (len(b.Command) > 0) || b.Maven != nil && b.Docker != nil || native && c.Repo == "" {
		return fmt.Errorf("%s: build needs an image and one command, Maven or Docker recipe", name)
	}
	if err := filesOK(b.projectInputs()); err != nil {
		return err
	}
	for _, key := range b.Env {
		if !variablePattern.MatchString(key) {
			return fmt.Errorf("%s: invalid build environment variable %q", name, key)
		}
	}
	if b.Maven != nil && (b.Maven.Dockerfile == "" || !javaVersion(b.Maven.Java)) {
		return fmt.Errorf("%s: Maven build needs a Dockerfile and Java major version", name)
	}
	if b.Docker != nil && b.Docker.Dockerfile == "" {
		return fmt.Errorf("%s: Docker build needs a Dockerfile", name)
	}
	return nil
}

// validateGroups checks the selections, conflicts, setup networks and the components that always run.
func (m Manifest) validateGroups() error {
	for name, selection := range m.Selections {
		if !namePattern.MatchString(name) || len(selection) == 0 {
			return fmt.Errorf("invalid selection %q", name)
		}
		// --service takes a selection before a component, so a selection with a component's name would hide that component
		if _, ok := m.Components[name]; ok {
			return fmt.Errorf("selection %q has the name of a component, which --service could then not choose alone: rename the selection (for example %q)", name, name+"-all")
		}
		if err := m.checkComponents(selection); err != nil {
			return err
		}
	}
	for _, conflict := range m.Conflicts {
		if len(conflict) < 2 {
			return errors.New("a conflict needs two or more components")
		}
		if err := m.checkComponents(conflict); err != nil {
			return err
		}
	}
	for _, step := range m.Setup {
		if step.Network != nil {
			if err := step.Network.validate(); err != nil {
				return err
			}
			if len(step.Command) != 0 || len(step.Check) != 0 {
				return errors.New("network setup cannot include a command")
			}
		}
	}
	if err := m.checkComponents(m.Always); err != nil {
		return fmt.Errorf("always: %w", err)
	}
	return nil
}

// validateEnvironments checks each environment's files and variables.
func (m Manifest) validateEnvironments() error {
	for name, env := range m.Environments {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("invalid environment %q", name)
		}
		if env.Private != "" && !relative(env.Private) {
			return fmt.Errorf("%s: private file must be relative to the workspace", name)
		}
		if err := filesOK(env.Values); err != nil {
			return err
		}
		for group, paths := range env.Overrides {
			if _, ok := m.Compose[group]; !ok {
				return fmt.Errorf("%s: unknown Compose group %q", name, group)
			}
			if err := filesOK(paths); err != nil {
				return err
			}
		}
		if err := m.validateTargets(name, env); err != nil {
			return err
		}
		for component, keys := range env.Required {
			if err := m.checkComponents([]string{component}); err != nil {
				return err
			}
			for _, key := range keys {
				if !variablePattern.MatchString(key) {
					return fmt.Errorf("%s/%s: invalid required variable %q", name, component, key)
				}
			}
		}
	}
	return nil
}

// validateTargets checks the remote targets of an environment.
func (m Manifest) validateTargets(name string, env Environment) error {
	for component, target := range env.Targets {
		if _, ok := m.Components[component]; !ok || m.Mode != "hub" || !variablePattern.MatchString(target.AddressVar) ||
			target.Protocol == "" || target.Port < 1 || target.Port > 65535 || !namePattern.MatchString(target.Network) {
			return fmt.Errorf("%s: invalid remote target for %s", name, component)
		}
		if err := m.checkComponents(target.Consumers); err != nil {
			return err
		}
		if target.Provider != "" && !namePattern.MatchString(target.Provider) {
			return fmt.Errorf("%s/%s: invalid provider %q", name, component, target.Provider)
		}
		if target.Check != nil {
			if err := target.Check.validate(); err != nil {
				return fmt.Errorf("%s/%s: %w", name, component, err)
			}
		}
	}
	return nil
}

// validateRouting checks the proxy, its gateway and the stream routes.
func (m Manifest) validateRouting() error {
	if m.Routing != nil {
		if proxy, ok := m.Components[m.Routing.Proxy]; !ok || proxy.Kind != "infra" {
			return errors.New("routing requires an infrastructure proxy component")
		}
		if m.Routing.Address != "" && !hostPattern.MatchString(m.Routing.Address) {
			return errors.New("invalid routing gateway hostname")
		}
		if m.Routing.GatewayCompose != nil {
			if m.Routing.GatewayStep != nil || !namePattern.MatchString(m.Routing.Gateway) {
				return errors.New("gateway_compose requires a named gateway and replaces gateway_step")
			}
			if err := m.Routing.GatewayCompose.validate(); err != nil {
				return err
			}
		}
		if m.Routing.ConnectNetwork != "" && (!namePattern.MatchString(m.Routing.ConnectNetwork) || m.Routing.Connect != nil) {
			return errors.New("connect_network must name one Docker network")
		}
		for name, route := range m.Routing.Routes {
			remote := route.Remote
			if remote == "" {
				remote = name
			}
			isTLS := route.TLSNameVar != ""
			if _, ok := m.Components[remote]; !ok || (!isTLS && route.Local != "" && !validEndpoint(route.Local)) ||
				(isTLS && !variablePattern.MatchString(route.TLSNameVar)) || route.Listen < 1 || route.Listen > 65535 {
				return fmt.Errorf("invalid stream route for %s", name)
			}
		}
	}
	return nil
}

func (m Manifest) checkComponents(names []string) error {
	for _, name := range names {
		if _, ok := m.Components[name]; !ok {
			return fmt.Errorf("unknown component %q", name)
		}
	}
	return nil
}
