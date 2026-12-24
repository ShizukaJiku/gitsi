package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// transition is persisted before any live change. Applied and Source still
// identify the selection to restore until the transaction is committed.
type transition struct {
	Touched        map[string]bool
	Listeners      []listenerChange
	RoutesCaptured bool
	Routes         []byte
	RouteMarker    []byte
	Effective      string
	Images         map[string]runningImage
	Undo           string
}

type runningImage struct {
	Reference  string
	ID         string
	Retained   string
	Containers []string `json:",omitempty"`
}

func (e Engine) forPlan(ctx context.Context, p *Plan, source string) (Engine, error) {
	if p == nil {
		return e, nil
	}
	e.Env = p.Environment
	if source != "" && e.Manifest.Mode == "hub" && source != e.Source {
		e.Source = source
		var err error
		e.Manifest, err = Read(ctx, e.Run, filepath.Join(source, "devstack.yml"))
		if err != nil {
			return e, err
		}
	}
	return e, nil
}

func (e Engine) identity(item Planned) string {
	group, service, _ := strings.Cut(item.Compose, "/")
	return e.composeProject(group) + "/" + service
}

func (e Engine) saveEffective(ctx context.Context, p *Plan, prior string, old Engine) (string, error) {
	if p == nil {
		return "", nil
	}
	groups := map[string][]string{}
	for _, item := range p.Components {
		if item.Compose != "" {
			c := e.Manifest.Components[item.Name]
			groups[c.Group] = append(groups[c.Group], c.Service)
		}
	}
	if len(groups) == 0 && e.Manifest.Routing == nil {
		return "", nil
	}
	dir, err := os.MkdirTemp(e.Work, "effective-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	for _, group := range sortedKeys(groups) {
		args := append([]string{"config", "--format", "json"}, groups[group]...)
		model, err := e.compose(ctx, Component{Group: group}, args...)
		if err != nil {
			return "", componentFailure(group, fmt.Errorf("cannot save effective Compose configuration: %w", err))
		}
		if model, err = e.contentMounts(model, true); err != nil {
			return "", componentFailure(group, fmt.Errorf("cannot copy what its services mount: %w", err))
		}
		if err := os.WriteFile(filepath.Join(dir, group+".json"), model, 0o600); err != nil {
			return "", err
		}
	}
	if err := e.keepHeldConfigs(p, dir, prior, old); err != nil {
		return "", err
	}
	if e.Manifest.Routing != nil {
		values := map[string]string{}
		for _, route := range e.Manifest.Routing.Routes {
			if key := route.TLSNameVar; key != "" {
				values[key] = e.HubValue(key)
			}
		}
		data, err := json.Marshal(values)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, "routing-values.json"), data, 0o600); err != nil {
			return "", err
		}
	}
	if err := e.saveBuildSources(dir, *p); err != nil {
		return "", err
	}
	ok = true
	return filepath.Base(dir), nil
}

func (e *Engine) loadRoutingValues(effective string) error {
	if e.Manifest.Routing == nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(e.Work, effective, "routing-values.json"))
	if errors.Is(err, os.ErrNotExist) {
		return e.LoadPrivate()
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &e.Private)
}

func (e Engine) removeEffective(name string) {
	if filepath.Base(name) == name && strings.HasPrefix(name, "effective-") {
		_ = os.RemoveAll(filepath.Join(e.Work, name))
	}
}

func (e Engine) runningImages(ctx context.Context, p *Plan) (map[string]runningImage, error) {
	images := map[string]runningImage{}
	if p == nil {
		return images, nil
	}
	projects := map[string]bool{}
	for _, item := range p.Components {
		if item.Compose != "" && item.Kind != "job" {
			group, _, _ := strings.Cut(item.Compose, "/")
			projects[e.composeProject(group)] = true
		}
	}
	for _, project := range sortedKeys(projects) {
		ids, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "ps", "-aq", "--filter", "label=com.docker.compose.project="+project)...)
		if err != nil {
			return nil, componentFailure(project, errors.New("cannot record running Compose images"))
		}
		if len(bytes.TrimSpace(ids)) == 0 {
			continue
		}
		args := append(e.docker(), "inspect", "--format", "{{index .Config.Labels \"com.docker.compose.service\"}} {{.Config.Image}} {{.Image}} {{.Id}}")
		out, err := e.Run(ctx, e.Source, nil, nil, append(args, strings.Fields(string(ids))...)...)
		if err != nil {
			return nil, componentFailure(project, errors.New("cannot identify running Compose images"))
		}
		for line := range strings.SplitSeq(string(out), "\n") {
			if fields := strings.Fields(line); len(fields) == 4 {
				key := project + "/" + fields[0]
				image := images[key]
				image.Reference, image.ID = fields[1], fields[2]
				image.Containers = append(image.Containers, fields[3])
				images[key] = image
			}
		}
	}
	for _, image := range images {
		slices.Sort(image.Containers)
	}
	return images, nil
}

// An existing Compose container without an applied record has no rollback data.
func (e Engine) checkSelectionOwnership(ctx context.Context, next Plan, old Engine, prior State) error {
	owned := map[string]bool{}
	if prior.Applied != nil {
		for _, item := range prior.Applied.Components {
			owned[old.identity(item)] = true
		}
	}
	if pending, pendingSource := prior.legacyPending(); pending != nil {
		legacy, err := e.forPlan(ctx, pending, pendingSource)
		if err != nil {
			return err
		}
		for _, item := range pending.Components {
			owned[legacy.identity(item)] = true
		}
	}
	if prior.Kept && prior.change != nil {
		maps.Copy(owned, prior.change.Touched) // containers of the kept attempt, whatever stage it reached
	}
	var newServices Plan
	for _, item := range next.Components {
		if item.Compose != "" && item.Kind != "job" && !owned[e.identity(item)] {
			newServices.Components = append(newServices.Components, item)
		}
	}
	images, err := e.runningImages(ctx, &newServices)
	if err != nil {
		return err
	}
	for _, item := range newServices.Components {
		identity := e.identity(item)
		if image, exists := images[identity]; exists && !slices.Equal(image.Containers, prior.stopped[identity]) {
			return componentFailure(item.Name, fmt.Errorf("compose service %s already has a container outside this devstack workspace; retire the previous deployment before applying", identity))
		}
	}
	return nil
}

func (e Engine) recordStoppedContainers(ctx context.Context, identity string, s *State) error {
	project, service, _ := strings.Cut(identity, "/")
	args := append(e.docker(), "ps", "-aq", "--no-trunc",
		"--filter", "label=com.docker.compose.project="+project,
		"--filter", "label=com.docker.compose.service="+service)
	out, err := e.Run(ctx, e.Source, nil, nil, args...)
	if err != nil {
		return errors.New("cannot record stopped containers")
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		delete(s.stopped, identity)
	} else {
		if s.stopped == nil {
			s.stopped = map[string][]string{}
		}
		slices.Sort(ids)
		s.stopped[identity] = ids
	}
	return nil
}
func (e Engine) begin(ctx context.Context, old Engine, s *State, affected ...Planned) error {
	prior := s.effective
	if prior == "" && s.Applied != nil {
		if err := old.LoadPrivate(); err != nil {
			return err
		}
		var err error
		prior, err = old.saveEffective(ctx, s.Applied, "", old)
		if err != nil {
			return err
		}
	}
	s.effective = prior
	images, err := old.runningImages(ctx, s.Applied)
	if err != nil {
		return err
	}
	s.change = &transition{Touched: map[string]bool{}, Images: images}
	if affected == nil && s.Applied != nil { // none given: all of them; an empty list is none of them
		affected = s.Applied.Components
	}
	for _, item := range affected {
		if item.Compose == "" || item.Kind == "job" {
			continue
		}
		key := old.identity(item)
		if image := images[key]; image.ID != "" {
			image.Retained = "gitsi-devstack-history:" + fingerprint([]string{s.Applied.Project, item.Name, image.ID})[:32]
			images[key] = image
		}
	}
	if err := e.save(s); err != nil {
		return err
	}
	// Keep old image content before building or replacing a container can drop its last reference.
	cleared := false
	for _, key := range sortedKeys(images) {
		image := images[key]
		if image.Retained == "" {
			continue
		}
		if _, err := old.Run(ctx, old.Source, nil, nil, append(old.docker(), "image", "tag", image.ID, image.Retained)...); err != nil {
			// The deployed image is already gone (pruned): there is nothing to preserve, and rollback could not restore it
			// either, so do not block the deployment that replaces it. Any other docker failure still stops here.
			if strings.Contains(err.Error(), "No such image") {
				image.Retained = ""
				images[key] = image
				cleared = true
				continue
			}
			return componentFailure(key, fmt.Errorf("retain deployed image before replacement: %w", err))
		}
	}
	if cleared {
		return e.save(s) // keep the state in step: do not record a retained tag that was never created
	}
	return nil
}

func (e Engine) touch(s *State, item Planned) error {
	if item.Kind == "job" {
		return nil
	}
	s.change.Touched[e.identity(item)] = true
	return e.save(s)
}

func readOptional(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func writeOptional(path string, raw []byte) error {
	if raw != nil {
		return fsx.WriteFileAtomic(path, raw, 0o600)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (e Engine) captureRoutes(s *State) error {
	if s.change.RoutesCaptured {
		return nil
	}
	routes, err := readOptional(e.routesFile())
	if err != nil {
		return err
	}
	marker, err := readOptional(e.routesMarker())
	if err != nil {
		return err
	}
	s.change.Routes, s.change.RouteMarker, s.change.RoutesCaptured = routes, marker, true
	return e.save(s)
}

func (e Engine) isProxy(p *Plan) bool {
	routing := e.Manifest.Routing
	return routing != nil && p != nil && slices.ContainsFunc(p.Components, func(item Planned) bool {
		return item.Name == routing.Proxy && item.Compose != ""
	})
}

func (e Engine) restoreService(ctx context.Context, item Planned, effective string, image runningImage) error {
	c := e.Manifest.Components[item.Name]
	if image.ID != "" && !strings.Contains(image.Reference, "@") && !strings.HasPrefix(image.Reference, "sha256:") {
		out, _ := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", image.Reference)...)
		if strings.TrimSpace(string(out)) != image.ID {
			if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "tag", image.ID, image.Reference)...); err != nil {
				if _, gone := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", image.ID)...); gone != nil {
					// nothing brings it back, and failing would leave every later command here
					e.report("Not restored: " + item.Name + ", whose previous image was deleted; the next up builds it")
					return nil
				}
				return err
			}
		}
	}
	_, err := e.composeEffective(ctx, c, effective, "up", "-d", "--no-deps", "--no-build", c.Service)
	return err
}

func (e Engine) composeEffective(ctx context.Context, c Component, effective string, args ...string) ([]byte, error) {
	return e.Run(ctx, e.Source, nil, nil, append(e.effectiveArgs(c.Group, filepath.Join(e.Work, effective, c.Group+".json")), args...)...)
}

// composeIn runs Compose on an already rendered model, or on the project's own files when effective is empty.
func (e Engine) composeIn(ctx context.Context, c Component, effective string, args ...string) ([]byte, error) {
	if effective != "" {
		return e.composeEffective(ctx, c, effective, args...)
	}
	return e.compose(ctx, c, args...)
}

// effectiveArgs is the Compose command for a group on an already rendered model.
func (e Engine) effectiveArgs(group, model string) []string {
	base := filepath.Join(e.Source, filepath.Dir(e.Manifest.Compose[group].Files[0]))
	return append(e.docker(), "compose", "--project-directory", base, "-p", e.composeProject(group), "-f", model)
}

func (e Engine) recover(ctx context.Context, s *State) error {
	change := s.change
	if change == nil {
		return nil
	}
	e.report("Restoring the previous devstack selection")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute+time.Duration(len(change.Touched))*time.Minute)
	defer cancel()
	if s.Failure == "" {
		s.Failure = "interrupted during " + s.Stage
	}
	s.Restoration = "in progress"
	markErr := e.save(s)
	restore := func() error {
		old, err := e.forPlan(ctx, s.Applied, s.Source)
		if err != nil {
			return err
		}
		next, err := e.forPlan(ctx, s.Pending, s.PendingSource)
		if err != nil {
			return err
		}
		result := next.changeListeners(ctx, old, change.Listeners, "restore")
		if change.RoutesCaptured {
			result = errors.Join(result, writeOptional(e.routesFile(), change.Routes), writeOptional(e.routesMarker(), change.RouteMarker))
		}
		if s.Pending != nil && len(change.Touched) > 0 {
			result = errors.Join(result, next.stopServices(ctx, *s.Pending, old, s.Applied, s, change.Touched, change.Effective))
		}
		if s.Applied != nil {
			for _, item := range s.Applied.Components {
				if item.Compose != "" && item.Kind != "job" && change.Touched[old.identity(item)] {
					image := change.Images[old.identity(item)]
					err := old.restoreService(ctx, item, s.effective, image)
					if err == nil && image.ID != "" && image.Reference != "" {
						if s.restoredTags == nil {
							s.restoredTags = map[string]string{}
						}
						s.restoredTags[image.Reference] = image.ID
					}
					result = errors.Join(result, componentFailure(item.Name, err))
				}
			}
		}
		if change.RoutesCaptured && old.isProxy(s.Applied) {
			result = errors.Join(result, old.connectRoutes(ctx, *s.Applied), old.reloadRoutes(ctx, s.effective))
		} else if old.isProxy(s.Applied) {
			proxy := old.Manifest.Components[old.Manifest.Routing.Proxy]
			if change.Touched[old.composeProject(proxy.Group)+"/"+proxy.Service] {
				result = errors.Join(result, old.connectRoutes(ctx, *s.Applied))
			}
		}
		return result
	}
	if err := restore(); err != nil {
		s.Restoration = "failed: " + err.Error()
		return errors.Join(markErr, err, e.save(s))
	}
	s.change, s.Restoration, s.Kept = nil, "restored", false
	if err := e.save(s); err != nil {
		s.change = change
		return errors.Join(markErr, err)
	}
	e.removeEffective(change.Effective)
	e.releaseTransitionImages(ctx, change, s.previous)
	return nil
}

// Recover finishes a previous interrupted operation before an edge prepares a new selection. A deployment kept on purpose
// for this environment stays: the up that follows continues it.
func (e Engine) Recover(ctx context.Context) error {
	release, err := lock(e.Work)
	if err != nil {
		return err
	}
	defer release()
	s, err := e.Status()
	if err != nil || s.KeptFor(e.Env) {
		return err
	}
	return e.recover(ctx, &s)
}

// LockProject serializes preparations and catalog retirement for one workspace.
func LockProject(work string) (func(), error) { return lock(work) }
