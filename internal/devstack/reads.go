package devstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// readVariable is ${NAME} without a default, as Spring, Quarkus or a shell file write it. A name with lowercase letters or dots is
// usually another property of the same file, not a variable. fallbackOf is what stands before a variable that is the default of
// another one: ${NAME:${OTHER}}.
var (
	readVariable = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)\}`)
	fallbackOf   = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*):[^{}]*$`)
)

// undeclaredReads warns about the variables that the files a component names in `reads` take without a default and its container
// does not receive: nobody declared them, so nothing else misses them until the service is used.
func (e Engine) undeclaredReads(ctx context.Context, p Plan) []string {
	var out []string
	for _, item := range p.Components {
		c := e.Manifest.Components[item.Name]
		if item.Compose == "" || len(c.Reads) == 0 {
			continue
		}
		service, ok := p.effectiveGroups[c.Group].model.Services[c.Service]
		if !ok {
			continue // its Compose configuration failed, and that is reported already
		}
		version := p.ServiceSource(item)
		if version.Worktree != nil && e.Worktrees[c.Repo] == "" {
			continue // a debugged copy, with changes that are in no commit
		}
		var given map[string]*string
		_ = json.Unmarshal(service.Environment, &given) // the effective model writes a map
		for _, file := range c.Reads {
			data, err := e.repoFile(ctx, c.Repo, version.Commit, file)
			if err != nil {
				out = append(out, item.Name+": "+file+", named in reads, could not be read, so its variables are not checked: "+firstLine(err))
				continue
			}
			missing := unreceived(string(data), given)
			if len(missing) > 0 {
				ofImage := e.imageVariables(ctx, item.Image)
				missing = slices.DeleteFunc(missing, func(name string) bool {
					_, unset := given[name] // which takes it from the image too
					return ofImage[name] && !unset
				})
			}
			if len(missing) > 0 {
				out = append(out, item.Name+": "+file+" reads variables without a default that its container does not receive: "+
					strings.Join(missing, ", ")+"; pass them in its Compose environment and, when they are private, name them in required")
			}
		}
	}
	return out
}

// unreceived names, in order, the variables without a default in text that are not in given.
func unreceived(text string, given map[string]*string) []string {
	missing := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, at := range readVariable.FindAllStringSubmatchIndex(line, -1) {
			if outer := fallbackOf.FindStringSubmatch(line[:at[0]]); outer != nil && given[outer[1]] != nil {
				continue // the default of one that is received
			}
			if name := line[at[2]:at[3]]; given[name] == nil {
				missing[name] = true
			}
		}
	}
	return sortedKeys(missing)
}

// imageVariables are the ones a container has without Compose: Docker's own and those of its image, when it is built already.
func (e Engine) imageVariables(ctx context.Context, image string) map[string]bool {
	names := map[string]bool{"HOSTNAME": true, "HOME": true, "PATH": true}
	if image == "" {
		return names
	}
	out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{json .Config.Env}}", image)...)
	var env []string
	if err == nil && json.Unmarshal(out, &env) == nil {
		for _, value := range env {
			name, _, _ := strings.Cut(value, "=")
			names[name] = true
		}
	}
	return names
}

// repoFile reads a file of a repository as it is built: from an explicit worktree, or at a commit of the hub's mirror or of the local
// clone. A commit the mirror does not have yet (an edge plans with the origin's) is read at the mirrored branch.
func (e Engine) repoFile(ctx context.Context, repo, commit, file string) ([]byte, error) {
	if dir := e.Worktrees[repo]; dir != "" {
		return os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
	}
	where, branch := []string{"-C", filepath.Join(e.Source, e.Manifest.Repositories[repo].Path)}, "refs/heads/"+e.Manifest.Repositories[repo].Branch
	if e.Bridge != "" {
		mirror, ref := e.mirrorLocation(repo)
		where, branch = []string{"--git-dir", mirror}, ref
	}
	show := func(ref string) ([]byte, error) {
		return e.Run(ctx, e.Source, nil, nil, gitCommand(append(where, "show", ref+":"+file)...)...)
	}
	if commit != "" {
		if _, err := e.Run(ctx, e.Source, nil, nil, gitCommand(append(where, "cat-file", "-e", commit+"^{commit}")...)...); err == nil {
			return show(commit)
		}
	}
	return show(branch)
}
