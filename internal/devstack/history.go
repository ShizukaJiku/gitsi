package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type previousDeployment struct {
	Effective string
	Version   ServiceVersion
	Image     runningImage
	Tag       string
}

func (e Engine) recordDeployments(ctx context.Context, prior State, next *Plan, effective string) (map[string]previousDeployment, error) {
	history := map[string]previousDeployment{}
	if next == nil || prior.Applied == nil || prior.Applied.Environment != next.Environment || prior.effective == "" || prior.change == nil {
		return history, nil
	}
	old := map[string]Planned{}
	for _, item := range prior.Applied.Components {
		old[item.Name] = item
	}
	for _, item := range next.Components {
		before, exists := old[item.Name]
		if !exists || item.Repo == "" || item.Compose != before.Compose || item.Repo != before.Repo || item.Name == prior.change.Undo {
			continue
		}
		if kept, ok := prior.previous[item.Name]; ok {
			history[item.Name] = kept
		}
		id := e.identity(item)
		image := prior.change.Images[id]
		if !prior.change.Touched[id] || image.Retained == "" {
			continue
		}
		version := prior.Applied.ServiceSource(before)
		tag := item.Image
		if strings.HasPrefix(image.Reference, heldPrefix) && next.ServiceSource(item).Hold {
			tag = image.Reference
		}
		out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", tag)...)
		if err != nil {
			return history, componentFailure(item.Name, errors.New("cannot verify deployed image for undo"))
		}
		sameConfig, err := e.sameServiceConfig(item, prior.effective, effective)
		if err != nil {
			return history, err
		}
		if strings.TrimSpace(string(out)) == image.ID && sameConfig && fingerprint(version) == fingerprint(next.ServiceSource(item)) {
			continue
		}
		history[item.Name] = previousDeployment{Effective: prior.effective, Version: version, Image: image, Tag: image.Retained}
	}
	return history, nil
}

func (e Engine) releaseTransitionImages(ctx context.Context, change *transition, previous map[string]previousDeployment) {
	if change == nil {
		return
	}
	retained := map[string]previousDeployment{}
	for key, image := range change.Images {
		if image.Retained != "" {
			retained[key] = previousDeployment{Tag: image.Retained}
		}
	}
	e.releaseHistoryImages(ctx, retained, previous)
}

func (e Engine) sameServiceConfig(item Planned, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	c := e.Manifest.Components[item.Name]
	first, err := e.readServiceModel(c, a)
	if err != nil {
		return false, err
	}
	second, err := e.readServiceModel(c, b)
	if err != nil {
		return false, err
	}
	return fingerprint(first.Services[c.Service]) == fingerprint(second.Services[c.Service]), nil
}

func (e Engine) releaseHistoryImages(ctx context.Context, from, to map[string]previousDeployment) {
	kept := map[string]bool{}
	for _, item := range to {
		kept[item.Tag] = true
	}
	for _, item := range from {
		if strings.HasPrefix(item.Tag, "gitsi-devstack-history:") && !kept[item.Tag] {
			_, _ = e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "rm", item.Tag)...)
		}
	}
}

func (e Engine) releaseDeployments(ctx context.Context, from, to State) {
	kept := map[string]bool{to.effective: true}
	for _, entry := range to.previous {
		kept[entry.Effective] = true
	}
	for _, name := range append(effectiveHistory(from.previous), from.effective) {
		if !kept[name] {
			e.removeEffective(name)
			kept[name] = true
		}
	}
	e.releaseHistoryImages(ctx, from.previous, to.previous)
}

func effectiveHistory(previous map[string]previousDeployment) []string {
	files := make([]string, 0, len(previous))
	for _, entry := range previous {
		files = append(files, entry.Effective)
	}
	return files
}

type composeSnapshot struct {
	Services map[string]json.RawMessage
	Declared map[string]json.RawMessage
	Fields   map[string]json.RawMessage
}

const declaredServices = "x-gitsi-declared-services"

func (e Engine) readServiceModel(c Component, effective string) (composeSnapshot, error) {
	model, err := e.readGroup(c.Group, effective)
	if err != nil {
		return model, err
	}
	if len(model.Services[c.Service]) == 0 {
		return model, fmt.Errorf("service %s is absent from the applied Compose configuration", c.Service)
	}
	return model, nil
}

func (e Engine) readGroup(group, effective string) (composeSnapshot, error) {
	data, err := os.ReadFile(filepath.Join(e.Work, effective, group+".json"))
	if err != nil {
		return composeSnapshot{}, err
	}
	return parseSnapshot(data)
}

func parseSnapshot(data []byte) (composeSnapshot, error) {
	model := composeSnapshot{}
	if err := json.Unmarshal(data, &model.Fields); err != nil {
		return model, err
	}
	if err := json.Unmarshal(model.Fields["services"], &model.Services); err != nil {
		return model, err
	}
	if raw := model.Fields[declaredServices]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &model.Declared); err != nil {
			return model, err
		}
	}
	return model, nil
}

func (m composeSnapshot) service(name string) (map[string]json.RawMessage, error) {
	if len(m.Services[name]) == 0 {
		return nil, nil
	}
	var service map[string]json.RawMessage
	err := json.Unmarshal(m.Services[name], &service)
	return service, err
}

func (m composeSnapshot) write(dir string, c Component, service map[string]json.RawMessage, hold bool) error {
	if hold {
		// Keep the settings from the last up so follow can release this hold.
		if m.Declared == nil {
			m.Declared = make(map[string]json.RawMessage)
		}
		if _, ok := m.Declared[c.Service]; !ok {
			m.Declared[c.Service] = m.Services[c.Service]
		}
	} else {
		delete(m.Declared, c.Service)
	}
	if len(m.Declared) == 0 {
		delete(m.Fields, declaredServices)
	} else {
		raw, err := json.Marshal(m.Declared)
		if err != nil {
			return err
		}
		m.Fields[declaredServices] = raw
	}
	raw, err := json.Marshal(service)
	if err != nil {
		return err
	}
	m.Services[c.Service] = raw
	raw, err = json.Marshal(m.Services)
	if err != nil {
		return err
	}
	m.Fields["services"] = raw
	raw, err = json.Marshal(m.Fields)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, c.Group+".json"), raw, 0o600)
}

func (m composeSnapshot) restoreService(from composeSnapshot, name string) (map[string]json.RawMessage, error) {
	service, err := from.service(name)
	if err != nil {
		return nil, err
	}
	return service, m.restoreResources(from, service)
}

func (m composeSnapshot) restoreResources(from composeSnapshot, service map[string]json.RawMessage) error {
	for _, kind := range []string{"networks", "volumes", "secrets", "configs"} {
		if len(from.Fields[kind]) == 0 || len(service[kind]) == 0 {
			continue
		}
		names, err := resourceNames(kind, service[kind])
		if err != nil {
			return err
		}
		if len(names) == 0 {
			continue
		}
		var previous map[string]json.RawMessage
		var current map[string]json.RawMessage
		if err := json.Unmarshal(from.Fields[kind], &previous); err != nil {
			return err
		}
		if len(m.Fields[kind]) != 0 {
			if err := json.Unmarshal(m.Fields[kind], &current); err != nil {
				return err
			}
		}
		if current == nil {
			current = make(map[string]json.RawMessage)
		}
		for _, name := range names {
			raw, exists := previous[name]
			if !exists {
				continue
			}
			if now, exists := current[name]; exists && fingerprint(raw) != fingerprint(now) {
				return fmt.Errorf("shared Compose %s entry %s changed and is required by the saved service", kind, name)
			}
			current[name] = raw
		}
		raw, err := json.Marshal(current)
		if err != nil {
			return err
		}
		m.Fields[kind] = raw
	}
	return nil
}

func resourceNames(kind string, raw json.RawMessage) ([]string, error) {
	if kind == "networks" {
		var networks map[string]json.RawMessage
		if err := json.Unmarshal(raw, &networks); err != nil {
			return nil, err
		}
		return sortedKeys(networks), nil
	}
	var mounts []struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(raw, &mounts); err != nil {
		return nil, err
	}
	var names []string
	for _, mount := range mounts {
		if kind != "volumes" || mount.Type == "volume" {
			names = append(names, mount.Source)
		}
	}
	return names, nil
}
