package devstack

import (
	"fmt"
	"maps"
	"slices"
)

// resolveExtends builds every environment that extends another one: it starts from the base (already resolved), drops the
// targets named in local, and adds what the environment declares itself. After this nothing else sees extends or local.
func (m *Manifest) resolveExtends() error {
	done := map[string]bool{}
	var resolve func(name string, path []string) error
	resolve = func(name string, path []string) error {
		env := m.Environments[name]
		if done[name] {
			return nil
		}
		if env.Extends == "" {
			if len(env.Local) > 0 {
				return fmt.Errorf("environment %s: local needs extends", name)
			}
			done[name] = true
			return nil
		}
		if slices.Contains(path, name) {
			return fmt.Errorf("environment %s extends itself through %v", name, path)
		}
		base, ok := m.Environments[env.Extends]
		if !ok {
			return fmt.Errorf("environment %s extends unknown environment %q", name, env.Extends)
		}
		if err := resolve(env.Extends, append(path, name)); err != nil {
			return err
		}
		base = m.Environments[env.Extends]
		out := env
		if out.Values == nil {
			out.Values = slices.Clone(base.Values)
		}
		if out.Private == "" {
			out.Private = base.Private
		}
		out.Overrides = maps.Clone(base.Overrides)
		if out.Overrides == nil && len(env.Overrides) > 0 {
			out.Overrides = map[string][]string{}
		}
		maps.Copy(out.Overrides, env.Overrides)
		out.Variables = maps.Clone(base.Variables)
		if out.Variables == nil && len(env.Variables) > 0 {
			out.Variables = map[string]string{}
		}
		maps.Copy(out.Variables, env.Variables)
		out.Required = map[string][]string{}
		for component, keys := range base.Required {
			out.Required[component] = slices.Clone(keys)
		}
		for component, keys := range env.Required {
			for _, key := range keys {
				if !slices.Contains(out.Required[component], key) {
					out.Required[component] = append(out.Required[component], key)
				}
			}
		}
		out.Targets = maps.Clone(base.Targets)
		for _, local := range env.Local {
			if _, ok := out.Targets[local]; !ok {
				return fmt.Errorf("environment %s: %q is not a remote target of %s, so it cannot be local", name, local, env.Extends)
			}
			delete(out.Targets, local)
		}
		if out.Targets == nil && len(env.Targets) > 0 {
			out.Targets = map[string]Target{}
		}
		maps.Copy(out.Targets, env.Targets)
		out.Extends, out.Local = "", nil
		m.Environments[name] = out
		done[name] = true
		return nil
	}
	for _, name := range sortedKeys(m.Environments) {
		if err := resolve(name, nil); err != nil {
			return err
		}
	}
	return nil
}
