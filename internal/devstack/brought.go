package devstack

import (
	"bytes"
	"encoding/json"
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

// AppliedPlan is what a project's folder has deployed, with only what says which commits that is; nil when nothing is. What another
// hub deployed later, and is not up here yet, goes first.
func AppliedPlan(work string) (*Plan, error) {
	s, err := Engine{Work: work}.Status()
	if err != nil || s.BroughtPlan != nil || s.Applied == nil {
		return s.BroughtPlan, err
	}
	p := &Plan{Project: s.Applied.Project, Environment: s.Applied.Environment, Revisions: s.Applied.Revisions, Worktrees: s.Applied.Worktrees, Services: s.Applied.Services,
		Off: s.Off, Without: s.Without}
	for _, item := range s.Applied.Components {
		p.Components = append(p.Components, Planned{Name: item.Name, Kind: item.Kind, Repo: item.Repo, Branch: item.Branch})
	}
	return p, nil
}

// BringPlan records in a project's folder what another hub had deployed, so that the next up keeps those commits and not the ones
// this machine deployed before. Nothing is written when it is the same.
func BringPlan(work string, p *Plan) error {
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
	was, err := json.Marshal(s.BroughtPlan)
	if err != nil {
		return err
	}
	now, err := json.Marshal(p)
	if err != nil || !s.BroughtTried && bytes.Equal(was, now) {
		return err
	}
	s.BroughtPlan, s.BroughtTried = p, false
	if p != nil {
		s.Off, s.Without = p.Off, p.Without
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
	// Own are the services with a version of their own, from devstack debug or a worktree: it is only on the hub that ran it.
	Own []string `json:"own,omitempty"`
}

// Deployed is what was last applied in a project's folder; false when nothing is.
func Deployed(work string) (Stack, bool, error) {
	s, err := Engine{Work: work}.Status()
	if err != nil || s.Applied == nil {
		return Stack{}, false, err
	}
	var own []string
	for _, item := range s.Applied.Components {
		if v := s.Applied.ServiceSource(item); v.Hold || v.Worktree != nil {
			own = append(own, item.Name)
		}
	}
	return Stack{Project: filepath.Base(work), Environment: s.Applied.Environment, Services: s.Applied.Requested, Own: own,
		Edge: slices.ContainsFunc(s.Applied.Components, func(item Planned) bool { return item.Kind == "remote" })}, true, nil
}

// broughtKey is the key to compare a record with: the recorded one when the image was brought and its sources are the same.
func broughtKey(s *State, job buildJob) string {
	if recorded, _, _ := strings.Cut(s.Builds[job.item.Name], ":"); s.Brought[job.item.Name] && sameSources(job.c.Build, s.BuildParts[job.item.Name], job.parts) {
		return recorded
	}
	return job.key
}
