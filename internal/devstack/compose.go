package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
)

type composeService struct {
	DependsOn map[string]struct {
		Condition string
	} `json:"depends_on"`
	Links       []string        `json:"links"`
	VolumesFrom []string        `json:"volumes_from"`
	NetworkMode string          `json:"network_mode"`
	IPC         string          `json:"ipc"`
	PID         string          `json:"pid"`
	Image       string          `json:"image"`
	Platform    string          `json:"platform"`
	Build       json.RawMessage `json:"build"`
	// Raw: without interpolation Compose may write them as lists. outsideHosts reads them from the effective models.
	ContainerName string          `json:"container_name"`
	Environment   json.RawMessage `json:"environment"`
	Networks      json.RawMessage `json:"networks"`
	Volumes       json.RawMessage `json:"volumes"`
}

type composeModel struct {
	Services map[string]composeService `json:"services"`
}

func (e Engine) docker() []string {
	args := []string{"docker"}
	if e.DockerContext != "" {
		args = append(args, "--context", e.DockerContext)
	}
	return args
}

func (e Engine) composeArgs(group string, metadata bool) []string {
	g := e.Manifest.Compose[group]
	env := e.Manifest.Environments[e.Env]
	base := filepath.Join(e.Source, filepath.Dir(g.Files[0]))
	args := append(e.docker(), "compose", "--project-directory", base, "-p", e.composeProject(group))
	for _, f := range slices.Concat(g.Files, env.Overrides[group]) {
		args = append(args, "-f", filepath.Join(e.Source, f))
	}
	if generated := e.generatedFile(group); generated != "" {
		args = append(args, "-f", generated)
	}
	if metadata {
		return append(args, "--profile", "*")
	}
	for _, f := range slices.Concat(env.Values, g.Values) {
		args = append(args, "--env-file", filepath.Join(e.Source, f))
	}
	return args
}

func (e Engine) composeProject(group string) string {
	if name := e.Manifest.Compose[group].Name; name != "" {
		return name
	}
	return e.Manifest.Project + "-" + group
}

// composeModels reads, once per group, the Compose model of every group a component lives in.
func (e Engine) composeModels(ctx context.Context) (map[string]composeModel, error) {
	models := map[string]composeModel{}
	for _, name := range sortedKeys(e.Manifest.Components) {
		c := e.Manifest.Components[name]
		if _, ok := models[c.Group]; ok || c.Kind == "virtual" {
			continue
		}
		args := append(e.composeArgs(c.Group, true), "config", "--no-interpolate", "--no-env-resolution", "--no-consistency", "--format", "json")
		out, err := e.Run(ctx, e.Source, nil, nil, args...)
		if err != nil {
			return nil, fmt.Errorf("compose group %s: %w", c.Group, err)
		}
		var model composeModel
		if err := json.Unmarshal(out, &model); err != nil {
			return nil, fmt.Errorf("compose group %s: %w", c.Group, err)
		}
		models[c.Group] = model
	}
	return models, nil
}
