/* Package devstack resolves and applies versioned Compose projects. */
package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/safe"
)

var namePattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")
var variablePattern = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

// Manifest is the versioned x-devstack extension in a YAML document.
type Manifest struct {
	Version      int                    `json:"version"`
	Project      string                 `json:"project"`
	Mode         string                 `json:"mode"`
	Files        []string               `json:"files"`
	Compose      map[string]Group       `json:"compose"`
	Repositories map[string]Repository  `json:"repositories"`
	Components   map[string]Component   `json:"components"`
	Environments map[string]Environment `json:"environments"`
	Selections   map[string][]string    `json:"selections"`
	Conflicts    [][]string             `json:"conflicts"`
	Setup        []Step                 `json:"setup"`
	Routing      *Routing               `json:"routing"`
	Dependencies map[string]Dependency  `json:"dependencies,omitempty"`
	// Always lists components that every selection includes (observability, for example), so no component repeats them.
	Always []string `json:"always,omitempty"`
	// FailurePatterns are the log lines that explain why a service of this project failed, best first.
	FailurePatterns []string `json:"failure_patterns,omitempty"`
	// Parallel, when set, starts services without waiting for the ones they require, at most this many at a time.
	Parallel int `json:"parallel,omitempty"`
}

// Group keeps Compose files relative to their original project directory.
type Group struct {
	Files  []string `json:"files"`
	Values []string `json:"values"`
	Name   string   `json:"name"`
}

// Repository identifies a branch at a Git origin or a colocated local clone.
type Repository struct {
	Origin string `json:"origin"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
}

// Component declares a runtime service, a job, or a logical dependency.
type Component struct {
	Group    string   `json:"group"`
	Service  string   `json:"service"`
	Kind     string   `json:"kind"`
	Image    string   `json:"image"`
	Repo     string   `json:"repo"`
	Build    *Build   `json:"build"`
	Requires []string `json:"requires"`
	Uses     []string `json:"uses"`
	// StartsAfter are the required services this one cannot start without: what Parallel still waits for.
	StartsAfter []string `json:"starts_after,omitempty"`
	Labels      []string `json:"labels"`
	Required    []string `json:"required"`
	Debug       string   `json:"debug,omitempty"`
	// ServedBy names the runtime component that answers a virtual destination locally. Selecting a consumer then pulls it in,
	// the same way requiring a dependency's local backing does; it has no effect while the destination is a remote target.
	ServedBy string `json:"served_by,omitempty"`
}

// Build lists the tools and input paths for a project-owned image builder.
type Build struct {
	Command []string     `json:"command"`
	Inputs  []string     `json:"inputs"`
	Tools   []string     `json:"tools"`
	Env     []string     `json:"env,omitempty"` // environment names that affect the artifact
	Maven   *MavenImage  `json:"maven,omitempty"`
	Docker  *DockerImage `json:"docker,omitempty"`
}

type MavenImage struct {
	Dockerfile string `json:"dockerfile"`
	Java       string `json:"java"`
	Format     bool   `json:"format,omitempty"`
	// SkipTestCompile builds with -Dmaven.test.skip=true (the test sources are not even compiled) instead of -DskipTests. It
	// fails the build of a module whose jar is needed by another one's tests, so it is opt-in.
	SkipTestCompile bool `json:"skip_test_compile,omitempty"`
}

type DockerImage struct {
	Dockerfile string            `json:"dockerfile"`
	Assets     string            `json:"assets,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
}

// Environment selects overrides, machine-owned values and remote destinations.
type Environment struct {
	Values    []string            `json:"values"`
	Overrides map[string][]string `json:"overrides"`
	Private   string              `json:"private"`
	Variables map[string]string   `json:"variables"`
	Required  map[string][]string `json:"required"`
	Targets   map[string]Target   `json:"targets"`
	// Extends makes this environment start from another one (values, private file, overrides, variables, required keys and
	// targets); what this one declares is added or replaces it per key. Local names the base's targets that are NOT remote here:
	// the component runs from the Compose files again. Both are resolved right after decoding and cleared.
	Extends string   `json:"extends,omitempty"`
	Local   []string `json:"local,omitempty"`
}

// Target describes a remote dependency. Its address stays in an edge variable.
type Target struct {
	AddressVar string       `json:"address_var"`
	Port       int          `json:"port"`
	Network    string       `json:"network"`
	Protocol   string       `json:"protocol,omitempty"`
	Consumers  []string     `json:"consumers"`
	Check      *TargetCheck `json:"check,omitempty"`
	// Provider makes the edge answer this target itself, on its loopback address, instead of dialing one. "azd-token" is built
	// in (access tokens from the edge's `azd auth token`); any other name is a command the edge owner defined on the edge
	// (`gitsi provider add`): the manifest only names it.
	Provider string `json:"provider,omitempty"`
	// Needs are the values (plain {KEY} placeholders of a dependency's env) the consumers must have: derived, never typed.
	Needs []string `json:"needs,omitempty"`
	// Bindings is what each consumer sees in its Compose service while this target is remote (from a dependency), by component.
	Bindings map[string]Binding `json:"bindings,omitempty"`
	// Env is what the components that require this target see in their environment while it is remote (from a dependency).
	Env map[string]string `json:"env,omitempty"`
	// Help describes, per value the user must set, what to put in it (from the dependency's keys and the address variable).
	Help map[string]string `json:"help,omitempty"`
}

// Step is a project command with an optional successful existence check.
type Step struct {
	Command []string       `json:"command"`
	Check   []string       `json:"check"`
	Tools   []string       `json:"tools"`
	Network *DockerNetwork `json:"network,omitempty"`
}

// Routing defines generated Nginx stream routes and an optional gateway container.
type Routing struct {
	Proxy          string           `json:"proxy"`
	Gateway        string           `json:"gateway"`
	GatewayStep    *Step            `json:"gateway_step"`
	GatewayCompose *GatewayCompose  `json:"gateway_compose,omitempty"`
	Connect        *Step            `json:"connect"`
	ConnectNetwork string           `json:"connect_network,omitempty"`
	Address        string           `json:"address"`
	Routes         map[string]Route `json:"routes"`
}

// Route maps a proxy port to a local endpoint or a private gateway listener.
type Route struct {
	Local      string `json:"local"`
	Listen     int    `json:"listen"`
	Remote     string `json:"remote"`
	TLSNameVar string `json:"tls_name_var"`
}

// Runner runs a tool with a working directory and additional environment.
type Runner func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error)

// Read loads and validates a manifest using the Compose YAML reader already required by devstack.
func Read(ctx context.Context, run Runner, filename string) (Manifest, error) {
	var m Manifest
	raw, err := os.ReadFile(filename)
	if err != nil {
		return m, err
	}
	var envelope struct {
		Devstack json.RawMessage `json:"x-devstack"`
	}
	fragments, err := Fragments(filename)
	if err != nil {
		return m, err
	}
	if len(fragments) > 0 || json.Unmarshal(raw, &envelope) != nil {
		args := []string{"docker", "compose", "-p", "gitsi-manifest", "-f", "-"}
		var stdin io.Reader = bytes.NewReader(raw)
		if len(fragments) > 0 { // stdin carries one file: with fragments Compose reads real paths and merges them in order
			args, stdin = []string{"docker", "compose", "-p", "gitsi-manifest", "-f", filepath.Base(filename)}, nil
			for _, f := range fragments {
				args = append(args, "-f", f)
			}
		}
		args = append(args, "config", "--no-interpolate", "--no-env-resolution")
		if len(fragments) > 0 {
			args = append(args, "--no-path-resolution")
		}
		out, err := run(ctx, filepath.Dir(filename), nil, stdin, append(args, "--format", "json")...)
		if err != nil {
			return m, fmt.Errorf("parse %s with Docker Compose: %w", filepath.Base(filename), err)
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			return m, fmt.Errorf("read Compose's manifest output: %w", err)
		}
	}
	if len(envelope.Devstack) == 0 {
		return m, errors.New("manifest requires an x-devstack mapping")
	}
	decoder := json.NewDecoder(bytes.NewReader(envelope.Devstack))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return m, fmt.Errorf("invalid x-devstack: %w", err)
	}
	if err := m.expandDependencies(); err != nil {
		return m, err
	}
	if err := m.resolveExtends(); err != nil {
		return m, err
	}
	m.deriveRequired()
	m.defaultProtocols()
	return m, m.validate()
}

// defaultProtocols fills the protocol label a target leaves out: the check kind, upper-cased, or TCP. It is only shown to the
// user, so it is derived.
func (m Manifest) defaultProtocols() {
	for _, env := range m.Environments {
		for component, target := range env.Targets {
			if target.Protocol == "" {
				target.Protocol = "TCP"
				if target.Check != nil && target.Check.Kind != "" {
					target.Protocol = strings.ToUpper(target.Check.Kind)
				}
			}
			env.Targets[component] = target
		}
	}
}

// FragmentsDir holds the manifest fragments next to the manifest; Compose merges them after it in path order.
const FragmentsDir = "devstack.d"

// Fragments lists, as slash paths relative to the manifest's directory, the YAML fragments of the manifest in merge order.
func Fragments(filename string) ([]string, error) {
	root := filepath.Join(filepath.Dir(filename), FragmentsDir)
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []string
	err := fs.WalkDir(os.DirFS(filepath.Dir(filename)), FragmentsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s: manifest fragments must be regular files", path)
		}
		if strings.HasSuffix(path, ".yml") {
			out = append(out, path) // WalkDir visits in lexical order
		}
		return nil
	})
	return out, err
}

func relative(value string) bool {
	return filepath.IsLocal(filepath.FromSlash(value)) && !strings.ContainsAny(value, "\\:\r\n") &&
		filepath.ToSlash(filepath.Clean(value)) == value && value != "."
}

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
	for name, group := range m.Compose {
		if !namePattern.MatchString(name) || len(group.Files) == 0 || (group.Name != "" && !namePattern.MatchString(group.Name)) {
			return fmt.Errorf("invalid Compose group %q", name)
		}
		if err := filesOK(slices.Concat(group.Files, group.Values)); err != nil {
			return err
		}
	}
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
		for _, key := range c.Required {
			if !variablePattern.MatchString(key) {
				return fmt.Errorf("%s: invalid required variable %q", name, key)
			}
		}
	}
	for name, selection := range m.Selections {
		if !namePattern.MatchString(name) || len(selection) == 0 {
			return fmt.Errorf("invalid selection %q", name)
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

// ProjectFiles returns the explicit public paths needed to reproduce the project configuration.
func (m Manifest) ProjectFiles() []string {
	all := slices.Clone(m.Files)
	for _, group := range m.Compose {
		all = append(all, slices.Concat(group.Files, group.Values)...)
	}
	for _, env := range m.Environments {
		all = append(all, env.Values...)
		for _, overrides := range env.Overrides {
			all = append(all, overrides...)
		}
	}
	for _, c := range m.Components {
		if c.Build != nil {
			all = append(all, c.Build.projectInputs()...)
		}
	}
	if m.Routing != nil && m.Routing.GatewayCompose != nil {
		all = append(all, m.Routing.GatewayCompose.File)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
