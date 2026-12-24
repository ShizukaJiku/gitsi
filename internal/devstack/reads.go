package devstack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// readVariable is ${NAME} without a default, as Spring, Quarkus or a shell file write it. A name with lowercase letters or dots is
// usually another property of the same file, not a variable.
var readVariable = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)\}`)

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
		var given map[string]*string
		_ = json.Unmarshal(service.Environment, &given) // the effective model writes a map
		for _, file := range c.Reads {
			data, err := e.repoFile(ctx, c.Repo, p.Revisions[c.Repo], file)
			if err != nil {
				out = append(out, item.Name+": "+file+", named in reads, could not be read, so its variables are not checked: "+firstLine(err))
				continue
			}
			missing := map[string]bool{}
			for line := range strings.SplitSeq(string(data), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					continue
				}
				for _, match := range readVariable.FindAllStringSubmatch(line, -1) {
					if given[match[1]] == nil {
						missing[match[1]] = true
					}
				}
			}
			if len(missing) > 0 {
				out = append(out, item.Name+": "+file+" reads variables without a default that its container does not receive: "+
					strings.Join(sortedKeys(missing), ", ")+"; pass them in its Compose environment and, when they are private, name them in required")
			}
		}
	}
	return slices.Clip(out)
}

// repoFile reads a file of a repository at a commit, or at its branch when none is known: from the hub's mirror, or the local clone.
func (e Engine) repoFile(ctx context.Context, repo, commit, file string) ([]byte, error) {
	if dir := e.Worktrees[repo]; dir != "" {
		return os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
	}
	if e.Bridge != "" {
		mirror, branch := e.mirrorLocation(repo)
		return e.Run(ctx, e.Source, nil, nil, gitCommand("--git-dir", mirror, "show", cmp.Or(commit, branch)+":"+file)...)
	}
	if dir := e.Manifest.Repositories[repo].Path; dir != "" {
		return os.ReadFile(filepath.Join(e.Source, dir, filepath.FromSlash(file)))
	}
	return nil, errors.New("this machine has no copy of " + repo)
}
