package provision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// The new hub's side of `setup move`: what it already holds, and placing what arrives.

const (
	moveStateOp   = "setup.move-state"
	moveInstallOp = "setup.move-install"
	moveItem      = "gitsi-move" // the mailbox item's name
	caPrefix      = "proxy-ca/"
	projectPrefix = "devstack/"
	mailPrefix    = "mailbox/"
)

type stateArgs struct {
	Files []string `json:"files,omitempty"` // names (movedPath) whose hash is wanted
	Tools []string `json:"tools,omitempty"`
	Java  []string `json:"java,omitempty"`
	Me    string   `json:"me,omitempty"` // the machine that asks
}

type hubState struct {
	Repos    map[string]map[string]string `json:"repos"`               // repo -> ref -> commit
	ReposDir string                       `json:"repos_dir,omitempty"` // where they are
	Projects map[string]string            `json:"projects"`
	Files    map[string]string            `json:"files"` // name -> SHA256; a missing file is absent
	Hosts    []string                     `json:"hosts"`
	Missing  []string                     `json:"missing"` // what the projects need to build and the hub lacks
	Mailbox  config.Mailbox               `json:"mailbox,omitzero"`
	Stale    []string                     `json:"stale,omitempty"` // private files and certificates of the copy that were not asked about: the hub has them no more
	// Hub says that this machine is a hub too, and You how it reaches the one that asks. Term is the latest change of hub it knows.
	Hub  bool           `json:"hub,omitempty"`
	Term int            `json:"term,omitempty"`
	You  config.Reserve `json:"you,omitzero"`
}

type installArgs struct {
	Item     string            `json:"item,omitempty"` // in the hub's inbox; none when only hosts are missing
	Projects map[string]string `json:"projects,omitempty"`
	Hosts    []string          `json:"hosts,omitempty"`
	Mailbox  *config.Mailbox   `json:"mailbox,omitempty"` // how the hub serves the mailbox; with it Hosts is the whole list, not what to add
	Term     int               `json:"term,omitempty"`    // of the hub that copies, with Mailbox
}

type installResult struct {
	SetAside string `json:"set_aside,omitempty"` // where the files that were different went
}

// HubOps are the operations the hub serves for this module (docs/HUB-OPS.md).
func (mod) HubOps() []module.HubOp {
	return []module.HubOp{{Name: moveStateOp, OnReserve: true, Run: hubMoveState}, {Name: moveInstallOp, OnReserve: true, Run: hubMoveInstall},
		{Name: moveReadyOp, OnReserve: true, Run: hubMoveReady}, {Name: moveActivateOp, OnReserve: true, Run: hubMoveActivate},
		{Name: moveImagesOp, OnReserve: true, Run: hubMoveImages}, {Name: moveYieldOp, Run: hubMoveYield}, {Name: moveStartOp, Run: hubMoveStart}, {Name: moveProgressOp, Run: hubMoveProgress},
		{Name: reserveAdmittedOp, Run: hubReserveAdmitted}, {Name: reserveLoginOp, Run: hubReserveLogin}}
}

// movedPath is where a moved file lives on this hub: devstack/<project>/<path>, proxy-ca/<name>, mailbox/<box>/<id>/<file>
// or the register of machines.
func movedPath(lay layout.Layout, at places, name string) (string, error) {
	invalid := &hubop.Error{Code: hubop.CodeInvalid, Message: fmt.Sprintf("%q is not a file gitsi moves", name)}
	if !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name || strings.ContainsAny(name, `\:`) {
		return "", invalid
	}
	if rel, ok := strings.CutPrefix(name, projectPrefix); ok && strings.Contains(rel, "/") {
		return filepath.Join(at.devstack, filepath.FromSlash(rel)), nil
	}
	if rel, ok := strings.CutPrefix(name, caPrefix); ok && !strings.Contains(rel, "/") {
		return filepath.Join(at.gateway, "proxy-ca", rel), nil
	}
	if rel, ok := strings.CutPrefix(name, mailPrefix); ok && mailFileRe.MatchString(rel) {
		return filepath.Join(filepath.FromSlash(lay.Mailbox), filepath.FromSlash(rel)), nil
	}
	if name == registerFile {
		return filepath.Join(filepath.FromSlash(lay.Home), filepath.FromSlash(name)), nil
	}
	return "", invalid
}

var mailFileRe = regexp.MustCompile(`^(inbox|outbox)/[0-9a-f]{16}/(data|meta\.json)$`)

func hubMoveState(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a stateArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	at, err := placesOf(env.Config, lay)
	if err != nil {
		return nil, err
	}
	st := hubState{ReposDir: filepath.ToSlash(at.repos), Files: map[string]string{}, Hosts: env.Config.Agent.Hosts, Mailbox: env.Config.Mailbox, Missing: devstack.ToolProblems(a.Tools, a.Java)}
	if st.Repos, err = bridgeRefs(ctx, st.ReposDir); err != nil {
		return nil, err
	}
	if st.Projects, err = devstack.Registered(at.devstack); err != nil {
		return nil, err
	}
	if st.Term, err = latestTerm(env.Config); err != nil {
		return nil, err
	}
	if st.Hub = env.Config.Role == config.RoleHub; st.Hub {
		list, err := machines.Of(env.Config).List()
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(list, func(m machines.Machine) bool { return m.ID == a.Me }); i >= 0 {
			st.You = list[i].Reserve.Reserve
		}
	}
	for _, name := range a.Files {
		p, err := movedPath(lay, at, name)
		if err != nil {
			return nil, err
		}
		if sum, _, err := fileSum(p); err == nil {
			st.Files[name] = sum
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if !st.Hub && len(a.Files) > 0 {
		if st.Stale, err = at.notIn(a.Files); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// notIn are the private files and the certificates p holds that are not in names. It looks only where a copy writes: a machine that
// was the hub has more of its own in those folders.
func (p places) notIn(names []string) (out []string, err error) {
	asked := map[string]bool{}
	for _, name := range names {
		asked[name] = true
	}
	roots := map[string]string{caPrefix: filepath.Join(p.gateway, "proxy-ca")}
	projects, err := os.ReadDir(p.devstack)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, project := range projects {
		// shortcut: a manifest may keep its values file outside private/, and one like that is not noticed; read the manifest if it happens
		for _, dir := range []string{"private", "folders"} {
			roots[projectPrefix+project.Name()+"/"+dir+"/"] = filepath.Join(p.devstack, project.Name(), dir)
		}
	}
	for prefix, root := range roots {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == ".git" { // never copied, as in devstack.Movables
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(root, file)
			if name := prefix + filepath.ToSlash(rel); err == nil && entry.Type().IsRegular() && entry.Name() != ".git" && !asked[name] {
				out = append(out, name)
			}
			return err
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	slices.Sort(out)
	return out, nil
}

func hubMoveInstall(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a installArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if a.Mailbox != nil && env.Config.Role == config.RoleHub { // it took the place of the hub that is copying here
		return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is the hub: it takes no copy of another one"}
	}
	for name := range a.Projects {
		if err := errors.Join(safe.FileName(name), safe.Name("project", name)); err != nil {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
		}
	}
	var hosts []string
	for _, h := range a.Hosts {
		host, err := gateway.EgressHost(h)
		if err != nil {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
		}
		hosts = append(hosts, host)
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	if a.Mailbox != nil {
		if err := staleHub(env.Config, a.Term); err != nil {
			if a.Item != "" { // it carries private values
				err = errors.Join(err, (&mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}).Remove(mailbox.Inbox, a.Item))
			}
			return nil, err
		}
	}
	var res installResult
	if a.Item != "" {
		at, err := placesOf(env.Config, lay)
		if err != nil {
			return nil, err
		}
		if res, err = installMoved(lay, at, a, env.Config.Role == config.RoleHub); err != nil {
			return nil, err
		}
	}
	if len(hosts) > 0 || a.Mailbox != nil {
		err = env.Config.Update(func(c *config.Config) error {
			if a.Mailbox == nil {
				c.Agent.Hosts = union(c.Agent.Hosts, hosts...)
				return nil
			}
			c.Agent.Hosts, c.Mailbox = hosts, *a.Mailbox
			return nil
		})
	}
	return res, err
}

// installMoved puts the uploaded files in their place. The item leaves the mailbox whatever happens: it carries private values.
// With keep, a file that was different is set aside; a reserve only holds what the hub sent it before.
func installMoved(lay layout.Layout, at places, a installArgs, keep bool) (res installResult, err error) {
	store := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
	f, it, err := store.Open(mailbox.Inbox, a.Item)
	if err != nil {
		return res, err
	}
	defer f.Close()
	if it.Name != moveItem || it.Kind != mailbox.Dir || it.Enc != mailbox.EncGzip {
		return res, errors.New("that mailbox item is not a move")
	}
	defer func() {
		f.Close()
		err = errors.Join(err, store.Remove(mailbox.Inbox, a.Item))
	}()
	if err := mailbox.Verify(it, f); err != nil {
		return res, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	home := filepath.FromSlash(lay.Home)
	tmp, err := os.MkdirTemp(home, ".move-") // in home: what it holds is renamed into place, never half-written
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)
	if err := archive.UnpackGzip(f, tmp, mailbox.DefaultMaxSize); err != nil {
		return res, err
	}
	for _, name := range slices.Sorted(maps.Keys(a.Projects)) {
		work := filepath.Join(at.devstack, name)
		if err := devstack.InstallRegistered(work, a.Projects[name], filepath.Join(tmp, "projects", name+".tar.gz")); err != nil {
			return res, fmt.Errorf("project %s: %w", name, err)
		}
	}
	files := filepath.Join(tmp, "files")
	if _, err := os.Stat(files); errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err := reserveNumbers(store, files); err != nil {
		return res, err
	}
	aside := filepath.Join(home, "before-move", time.Now().Format("20060102-150405"))
	err = filepath.WalkDir(files, func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(files, p)
		if err != nil {
			return err
		}
		dest, err := movedPath(lay, at, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		if _, err := os.Lstat(dest); err == nil && keep { // only files that differ are sent
			old := filepath.Join(aside, rel)
			if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
				return err
			}
			if err := moveFile(dest, old); err != nil {
				return err
			}
			res.SetAside = filepath.ToSlash(aside)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		return moveFile(p, dest)
	})
	return res, err
}

// reserveNumbers keeps for the mailbox items under files, in store, the numbers they come with.
func reserveNumbers(store *mailbox.Store, files string) error {
	from := &mailbox.Store{Root: filepath.Join(files, "mailbox")}
	var moved []mailbox.Item
	for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		items, err := from.List(box)
		if err != nil {
			return err
		}
		moved = append(moved, items...)
	}
	return store.MakeRoom(moved)
}

// rename moves a file within a volume. A variable for tests.
var rename = fsx.RenameRetry

// moveFile moves a file, also to another volume, where a rename cannot: it is copied next to the destination, so it never
// appears half-written there, and then the source goes.
func moveFile(from, to string) error {
	if rename(from, to) == nil {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(to), ".move-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name()) // nothing to remove once renamed
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Chmod(info.Mode().Perm()), out.Close()); err != nil {
		return err
	}
	if err := rename(out.Name(), to); err != nil {
		return err
	}
	in.Close() // Windows does not remove an open file
	return os.Remove(from)
}

// bridgeRefs reads every bare repo of a bridge folder: its refs and their commits.
func bridgeRefs(ctx context.Context, repos string) (map[string]map[string]string, error) {
	entries, err := os.ReadDir(filepath.FromSlash(repos))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	g, out := gitx.New(""), map[string]map[string]string{}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".git")
		if !ok || !entry.IsDir() {
			continue
		}
		// safe.directory: a repo an administrator session created may belong to the Administrators group
		list, err := g.Out(ctx, "-c", "safe.directory=*", "--git-dir", filepath.Join(filepath.FromSlash(repos), entry.Name()),
			"for-each-ref", "--format=%(objectname) %(refname)")
		if err != nil {
			return nil, err
		}
		refs := map[string]string{}
		for line := range strings.Lines(list) {
			if commit, ref, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
				refs[ref] = commit
			}
		}
		out[name] = refs
	}
	return out, nil
}

func fileSum(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
