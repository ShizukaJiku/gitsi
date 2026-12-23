package provision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// newHub is the hub `setup move` copies to.
type newHub struct {
	transport.Transport
	lay     layout.Layout
	git     *gitx.Git // logs in to that hub as gitsi does
	repoURL func(repos, name string) string
	repos   string // where it takes the repos (hubState.ReposDir)
	reserve bool   // it is prepared to be the hub, and still an edge (move_here.go)
	keyFile string
	os      string
}

func (h *newHub) call(ctx context.Context, env *module.Env, op string, args, result any) error {
	c, ok := h.Transport.(transport.Caller)
	if !ok {
		return errors.New("this connection to the new hub cannot run hub operations")
	}
	return hubop.Call(ctx, c, h.lay.Binary, op, args, result, nil, func(line string) { env.Debugf("new hub: %s", line) })
}

// movedFile is a file to copy: one on disk, or content made for the new hub.
type movedFile struct {
	path string
	data []byte
	sum  string
	size int64
}

// holdings is what this hub holds that another one needs.
type holdings struct {
	lay      layout.Layout
	repos    map[string]map[string]string
	projects []devstack.Movable
	files    map[string]movedFile // by movedPath name
	hosts    []string
}

// readHoldings reads them; the waiting mailbox items only when mail is set.
func readHoldings(ctx context.Context, env *module.Env, remoteHome string, mail bool) (h holdings, err error) {
	if h.lay, err = env.HubLayout(ctx); err != nil {
		return h, err
	}
	if h.repos, err = bridgeRefs(ctx, h.lay.Repos); err != nil {
		return h, err
	}
	if h.projects, err = devstack.Movables(ctx, devstack.Exec, devstack.Root(h.lay.Home), path.Join(remoteHome, "devstack")); err != nil {
		return h, err
	}
	h.hosts, h.files = env.Config.Agent.Hosts, map[string]movedFile{}
	add := func(name, from string) error {
		sum, size, err := fileSum(from)
		h.files[name] = movedFile{path: from, sum: sum, size: size}
		return err
	}
	for _, p := range h.projects {
		for rel, from := range p.Files {
			if err := add(projectPrefix+p.Name+"/"+rel, from); err != nil {
				return h, err
			}
		}
		for rel, data := range p.Values {
			sum := sha256.Sum256(data)
			h.files[projectPrefix+p.Name+"/"+rel] = movedFile{data: data, sum: hex.EncodeToString(sum[:]), size: int64(len(data))}
		}
	}
	if mail {
		for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
			items, err := (&mailbox.Store{Root: filepath.FromSlash(h.lay.Mailbox)}).List(box)
			if err != nil {
				return h, err
			}
			for _, it := range items {
				for _, file := range []string{"data", "meta.json"} {
					rel := string(box) + "/" + it.ID + "/" + file
					if it.Name == moveItem {
						continue // left by a copy to this hub that was cut
					}
					if err := add(mailPrefix+rel, filepath.Join(filepath.FromSlash(h.lay.Mailbox), filepath.FromSlash(rel))); err != nil {
						return h, err
					}
				}
			}
		}
	}
	opts, err := gateway.LocalOptions()
	if err != nil {
		return h, err
	}
	cas, err := os.ReadDir(filepath.Join(opts.Directory, "proxy-ca"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return h, err
	}
	for _, ca := range cas {
		if ca.Type().IsRegular() {
			if err := add(caPrefix+ca.Name(), filepath.Join(opts.Directory, "proxy-ca", ca.Name())); err != nil {
				return h, err
			}
		}
	}
	return h, nil
}

// query is the state to ask the new hub for, to compare it with h.
func (h holdings) query() stateArgs {
	tools, java := map[string]bool{}, map[string]bool{}
	for _, p := range h.projects {
		tools["git"], tools["docker"] = true, true
		for _, t := range p.Tools {
			tools[t] = true
		}
		for _, v := range p.Java {
			java[v] = true
		}
	}
	return stateArgs{Files: slices.Sorted(maps.Keys(h.files)), Tools: slices.Sorted(maps.Keys(tools)), Java: slices.Sorted(maps.Keys(java))}
}

// pending is what the new hub does not hold, or holds different.
type pending struct {
	repos    []string
	mirrors  []string // repos where only refs/gitsi/ differs: an edge refreshes those
	projects []devstack.Movable
	files    []string
	hosts    []string
}

func (h holdings) missingIn(st hubState) (p pending) {
	for _, name := range slices.Sorted(maps.Keys(h.repos)) {
		there, exists := st.Repos[name]
		own, mirror := !exists, false
		for ref, commit := range h.repos[name] {
			if there[ref] != commit {
				mirror = true
				// a mirror the new hub lacks is missing; one it holds at another commit is its own
				own = own || there[ref] == "" || !strings.HasPrefix(ref, "refs/gitsi/")
			}
		}
		if own {
			p.repos = append(p.repos, name)
		} else if mirror {
			p.mirrors = append(p.mirrors, name)
		}
	}
	for _, m := range h.projects {
		if st.Projects[m.Name] != m.Digest {
			p.projects = append(p.projects, m)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(h.files)) {
		if st.Files[name] != h.files[name].sum {
			p.files = append(p.files, name)
		}
	}
	for _, host := range h.hosts {
		if !slices.Contains(st.Hosts, host) {
			p.hosts = append(p.hosts, host)
		}
	}
	return p
}

func (p pending) empty() bool {
	return len(p.repos)+len(p.mirrors)+len(p.projects)+len(p.files)+len(p.hosts) == 0
}
