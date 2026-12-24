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
)

var namePattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")
var variablePattern = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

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
	if err := m.validate(); err != nil {
		return m, err
	}
	return m, m.Trust.load(filepath.Dir(filename), m)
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
	if m.Trust != nil {
		all = append(all, m.Trust.File)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
