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
	type service struct {
		Environment map[string]string `json:"environment,omitempty"`
		Volumes     []string          `json:"volumes,omitempty"`
	}
	services := map[string]service{}
	if t := e.Manifest.Trust; t != nil {
		for _, consumer := range e.remoteConsumers() {
			if c := e.Manifest.Components[consumer]; c.Group == group && c.Service != "" {
				services[c.Service] = service{t.env(consumer), []string{filepath.ToSlash(t.folder(e.Work)) + ":" + trustMount + ":ro"}}
			}
		}
	}
	for _, name := range sortedKeys(targets) {
		bindings := targets[name].Bindings
		for _, consumer := range sortedKeys(bindings) {
			c := e.Manifest.Components[consumer]
			if c.Group != group || c.Service == "" {
				continue
			}
			s := services[c.Service]
			if s.Environment == nil && len(bindings[consumer].Env) > 0 {
				s.Environment = map[string]string{}
			}
			for k, v := range bindings[consumer].Env {
				s.Environment[k] = v
			}
			for _, v := range bindings[consumer].Volumes {
				if !slices.Contains(s.Volumes, v) {
					s.Volumes = append(s.Volumes, v)
				}
			}
			services[c.Service] = s
		}
	}
	if len(services) == 0 {
		return nil
	}
	content, _ := json.MarshalIndent(map[string]any{"services": services}, "", "  ") // plain values cannot fail
	return append(content, '\n')
}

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

// Generated returns every group's generated override, for display (`devstack config generated`).
func (e Engine) Generated() map[string]string { return e.generatedAll() }

// generatedFile writes the group's generated override in the work directory and returns its path, or "" when there is none.
// A failed write leaves the path anyway: Compose then names the missing file, which is the real problem.
func (e Engine) generatedFile(group string) string {
	content := e.generatedOverride(group)
	if content == nil || e.Work == "" {
		return ""
	}
	if t := e.Manifest.Trust; t != nil {
		_ = t.write(e.Work)
	}
	path := filepath.Join(e.Work, "generated", group+"."+e.Env+".yml")
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, content) {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		_ = fsx.WriteFileAtomic(path, content, 0o600)
	}
	return path
}
