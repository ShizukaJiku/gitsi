package devstack

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
)

// unsent is the project path of a bind mount's source that no part of the manifest includes, "" for any other: a registered
// project holds only what the manifest names, and Docker makes an empty folder of what is missing. It does not look at the disk,
// because once Docker made that folder the path exists.
func (e Engine) unsent(source string) string {
	if _, registered := relativeTo(e.Work, e.Source); !registered && !e.Transient || !filepath.IsAbs(source) {
		return ""
	}
	rel, inside := relativeTo(e.Source, source)
	rel = filepath.ToSlash(rel)
	if !inside || rel == "." {
		return ""
	}
	if slices.ContainsFunc(e.Manifest.ProjectFiles(), func(file string) bool {
		// shortcut: a mounted folder with only some of its files declared is not reported, the hub cannot know of the others
		return file == rel || strings.HasPrefix(rel, file+"/") || strings.HasPrefix(file, rel+"/")
	}) {
		return ""
	}
	return rel
}

// unsentMounts warns about what the selected services mount from the project and never reaches the hub.
func (e Engine) unsentMounts(p Plan) []string {
	users := map[string][]string{}
	for _, item := range p.Components {
		if item.Compose == "" {
			continue
		}
		c := e.Manifest.Components[item.Name]
		var volumes []struct{ Type, Source string }
		_ = json.Unmarshal(p.effectiveGroups[c.Group].model.Services[c.Service].Volumes, &volumes) // the effective model writes objects
		for _, v := range volumes {
			if rel := e.unsent(v.Source); v.Type == "bind" && rel != "" && !slices.Contains(users[rel], item.Name) {
				users[rel] = append(users[rel], item.Name)
			}
		}
	}
	var out []string
	for _, rel := range sortedKeys(users) {
		out = append(out, strings.Join(users[rel], ", ")+" mounts "+rel+", which the manifest does not include, so the hub does not have it: add it to files: in the manifest")
	}
	return out
}
