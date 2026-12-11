package devstack

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// generatedOverride is the Compose override a group gets in this environment from the dependencies that are remote in it: the
// variables their consumers must see. Only the components that require the dependency are touched, and the base Compose files
// stay as they are (in the local profile no target exists, so nothing is generated). It is JSON, which Compose reads as YAML.
// Two dependencies setting the same variable of one service: the later name wins, in name order.
func (e Engine) generatedOverride(group string) []byte {
	targets := e.Manifest.Environments[e.Env].Targets
	services := map[string]map[string]string{}
	for _, name := range sortedKeys(targets) {
		env := targets[name].Env
		if len(env) == 0 {
			continue
		}
		for _, consumer := range sortedKeys(e.Manifest.Components) {
			c := e.Manifest.Components[consumer]
			if c.Group != group || c.Service == "" || !slices.Contains(c.Requires, name) {
				continue
			}
			if services[c.Service] == nil {
				services[c.Service] = map[string]string{}
			}
			for k, v := range env {
				services[c.Service][k] = v
			}
		}
	}
	if len(services) == 0 {
		return nil
	}
	type service struct {
		Environment map[string]string `json:"environment"`
	}
	out := map[string]map[string]service{"services": {}}
	for name, env := range services {
		out["services"][name] = service{env}
	}
	content, _ := json.MarshalIndent(out, "", "  ") // maps of strings cannot fail
	return append(content, '\n')
}

// Generated returns every group's generated override, for display (`devstack config generated`).
func (e Engine) Generated() map[string]string { return e.generatedAll() }

// generatedAll is every group's generated override, for the deployment fingerprint: a changed binding recreates the selection.
func (e Engine) generatedAll() map[string]string {
	all := map[string]string{}
	for group := range e.Manifest.Compose {
		if content := e.generatedOverride(group); content != nil {
			all[group] = string(content)
		}
	}
	return all
}

// generatedFile writes the group's generated override in the work directory and returns its path, or "" when there is none.
// A failed write leaves the path anyway: Compose then names the missing file, which is the real problem.
func (e Engine) generatedFile(group string) string {
	content := e.generatedOverride(group)
	if content == nil || e.Work == "" {
		return ""
	}
	path := filepath.Join(e.Work, "generated", group+"."+e.Env+".yml")
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, content) {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		_ = fsx.WriteFileAtomic(path, content, 0o600)
	}
	return path
}
