package devstack

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// An image that another hub built is brought with the record of its build (gitsi move here). The build key covers this machine's
// tools (PATH, where Java is), so it never matches on another one: a brought image serves while everything else is the same.

// BuildRecord is what the state keeps of the image built for a component.
type BuildRecord struct {
	Key   string            `json:"key"`
	Image string            `json:"image"` // its ID, or its name while it travels: each Docker engine gives it its own ID
	Parts map[string]string `json:"parts,omitempty"`
}

// BuildRecords are the ones of a project's folder, by component.
func BuildRecords(work string) (map[string]BuildRecord, error) {
	s, err := Engine{Work: work}.Status()
	if err != nil {
		return nil, err
	}
	out := map[string]BuildRecord{}
	for name, build := range s.Builds {
		if key, id, ok := strings.Cut(build, ":"); ok && id != "" {
			out[name] = BuildRecord{Key: key, Image: id, Parts: s.BuildParts[name]}
		}
	}
	return out, nil
}

// BringBuilds records in a project's folder the builds that another hub made, whose images are here already.
func BringBuilds(work string, builds map[string]BuildRecord) error {
	release, err := lock(work)
	if err != nil {
		return err
	}
	defer release()
	e := Engine{Work: work}
	s, err := e.Status()
	if err != nil {
		return err
	}
	if s.BuildParts == nil {
		s.BuildParts = map[string]map[string]string{}
	}
	if s.Brought == nil {
		s.Brought = map[string]bool{}
	}
	for name, b := range builds {
		s.Builds[name], s.BuildParts[name], s.Brought[name] = b.Key+":"+b.Image, b.Parts, true
	}
	return e.save(&s)
}

// sameSources says whether two builds only differ in the machine that makes them. What the recipe itself asks for (Env) counts.
func sameSources(b *Build, old, now map[string]string) bool {
	rest := func(parts map[string]string) map[string]string {
		out := maps.Clone(parts)
		maps.DeleteFunc(out, func(name, _ string) bool {
			tool, ok := strings.CutPrefix(name, "tool ")
			return ok && !slices.Contains(b.Env, tool)
		})
		return out
	}
	return len(old) > 0 && maps.Equal(rest(old), rest(now))
}

// Stack is a project with something deployed.
type Stack struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Services    []string `json:"services"`
	// Edge says that it uses destinations an edge reaches: only that edge can start it.
	Edge bool `json:"edge,omitempty"`
}

// Deployed is what was last applied in a project's folder; false when nothing is.
func Deployed(work string) (Stack, bool, error) {
	s, err := Engine{Work: work}.Status()
	if err != nil || s.Applied == nil {
		return Stack{}, false, err
	}
	return Stack{Project: filepath.Base(work), Environment: s.Applied.Environment, Services: s.Applied.Requested,
		Edge: slices.ContainsFunc(s.Applied.Components, func(item Planned) bool { return item.Kind == "remote" })}, true, nil
}

// broughtKey is the key to compare a record with: the recorded one when the image was brought and its sources are the same.
func broughtKey(s *State, job buildJob) string {
	if recorded, _, _ := strings.Cut(s.Builds[job.item.Name], ":"); s.Brought[job.item.Name] && sameSources(job.c.Build, s.BuildParts[job.item.Name], job.parts) {
		return recorded
	}
	return job.key
}
