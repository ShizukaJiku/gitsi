package provision

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// `setup move` copies to another hub what this one holds: bridge repos, registered projects with their private values and the
// folders those name, the proxy's CAs and the agents' hosts. This hub keeps working (until -finish, in move_finish.go) and nothing is deleted on either side: a
// ref that moved on there stays, and a different file there is set aside. Running it again copies only what is missing.
// The new hub's side is in move_hub.go.

// newHub is the hub `setup move` copies to.
type newHub struct {
	transport.Transport
	lay     layout.Layout
	git     *gitx.Git // logs in to that hub as gitsi does
	repoURL func(name string) string
	keyFile string
	os      string
}

func (h *newHub) call(ctx context.Context, env *module.Env, op string, args, result any) error {
	c, ok := h.Transport.(transport.Caller)
	if !ok {
		return errors.New("this connection to the new hub cannot run hub operations")
	}
	return hubop.Call(ctx, c, h.lay.Binary, op, "", args, result, nil, func(line string) { env.Debugf("new hub: %s", line) })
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

const moveUsage = "usage: gitsi setup move -host <new-hub-ip> -user <user-on-it> [-dry-run] [-port N] [-key file] [-yes]\n       gitsi setup move -finish | -undo [-dry-run] [-yes]"

func setupMoveCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("setup move", env.Stderr)
	host := fs.String("host", "", "the new hub's IP or name")
	user := fs.String("user", "", "user on the new hub")
	port := fs.Int("port", 0, "the new hub's SSH port (default 22)")
	key := fs.String("key", "", "private key (default ~/.ssh/gitsi_ed25519; created when missing)")
	dry := fs.Bool("dry-run", false, "show what would be copied and what the new hub lacks, without copying")
	yes := fs.Bool("yes", false, "do not ask before copying or handing over")
	finish := fs.Bool("finish", false, "copy what is left and hand over: this machine becomes an edge of the new hub and closes its SSH server")
	undo := fs.Bool("undo", false, "after -finish, make this machine the hub again, with what it held")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *finish || *undo {
		if fs.NArg() != 0 || *finish && *undo || *host != "" || *user != "" || *port != 0 || *key != "" {
			return errors.New(moveUsage)
		}
		return handoverCmd(ctx, env, runtime.GOOS, IsAdmin, *undo, *dry, *yes)
	}
	if env.Config.Role != config.RoleHub {
		return errors.New("this machine is not a hub: run setup move on the hub whose content you want to copy")
	}
	if fs.NArg() != 0 || *host == "" || *user == "" {
		return errors.New(moveUsage)
	}
	if err := errors.Join(safe.Name("host", *host), safe.Name("user", *user)); err != nil {
		return err
	}
	if *port < 0 || *port > 65535 {
		return fmt.Errorf("invalid port: %d (0-65535; 0 = 22)", *port)
	}
	if ip := net.ParseIP(*host); (ip != nil && ip.IsLoopback()) || isThisMachine(ctx, *host) {
		return fmt.Errorf("%s is this machine: -host is the new hub. Nothing was copied", *host)
	}
	hub, err := dialNewHub(ctx, env, *host, *user, *port, *key, true)
	if err != nil {
		return err
	}
	if err := moveTo(ctx, env, hub, *dry, *yes, false); err != nil {
		return err
	}
	if !*dry {
		err := env.Config.Update(func(c *config.Config) error {
			c.Move.Hub = config.Hub{Host: *host, User: *user, Port: *port, KeyFile: hub.keyFile, Alias: "gitsi-hub", OS: hub.os}
			return nil
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, "This machine is still the hub. To hand over to the new one: gitsi setup move -finish")
		_ = policy.Audit(env.Config.Policy, "setup.move", *user+"@"+*host)
	}
	return nil
}

// dialNewHub logs in to the new hub, pairing this machine with it first when needed, and learns its layout. With wait, it
// waits for that hub to admit this machine. This hub's configuration is not touched.
func dialNewHub(ctx context.Context, env *module.Env, host, user string, port int, key string, wait bool) (*newHub, error) {
	keyFile, err := ensureKey(ctx, env, key)
	if err != nil {
		return nil, err
	}
	t := &transport.SSHExec{Host: host, User: user, Port: port, KeyFile: keyFile}
	login := initConnectionCheck
	if wait {
		login = func(ctx context.Context, t *transport.SSHExec) (transport.Result, error) {
			return waitAdmitted(ctx, env, t)
		}
	}
	res, err := login(ctx, t)
	if ctx.Err() != nil {
		return nil, err
	}
	if !wait && err != nil {
		return nil, err
	}
	if !loggedIn(res, err) {
		if fe, ok := fault.As(err); ok && !awaitsHub(err) {
			return nil, fe
		}
		if !awaitsHub(err) || !interactive(env) { // otherwise it was printed before waiting
			printHubCommand(env, err, host, port, user, keyFile)
		}
		return nil, errors.New("the new hub does not admit this machine yet: run the command above there, then this one again")
	}
	if hk, err := VerifyHostKey(ctx, hostScanner, host, port, "", ""); err == nil {
		fmt.Fprintf(env.Stdout, "New hub: %s@%s, fingerprint %s\n", user, host, hk.Fingerprint)
	}
	tmp, err := os.MkdirTemp("", "gitsi-move-") // the layout's cache: the usual one belongs to this machine's own hub
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	r := &hubview.Resolver{Transport: t, Config: &config.Config{Hub: config.Hub{Host: host, User: user, Port: port}}, CachePath: filepath.Join(tmp, "layout.json")}
	lay, a, err := r.Announce(ctx)
	if err != nil {
		return nil, err
	}
	t.OS = a.OS
	g := &gitx.Git{Run: gitx.EnvRunner("GIT_SSH_COMMAND="+t.GitSSHCommand(), "GIT_TERMINAL_PROMPT=0")}
	return &newHub{Transport: t, lay: lay, git: g, keyFile: keyFile, os: a.OS, repoURL: func(name string) string {
		return user + "@" + host + ":" + strings.TrimRight(lay.Repos, "/") + "/" + name + ".git"
	}}, nil
}

// moveTo copies to hub what it lacks and checks it there. The last copy, the one of -finish, takes the waiting mailbox items too
// (earlier they would be delivered twice) and only prints problems.
func moveTo(ctx context.Context, env *module.Env, hub *newHub, dry, yes, last bool) error {
	end := env.Progress().Phase("Comparing both hubs")
	h, err := readHoldings(ctx, env, hub.lay.Home, last)
	var st hubState
	if err == nil {
		err = hub.call(ctx, env, moveStateOp, h.query(), &st)
	}
	end()
	if err != nil {
		return err
	}
	todo := h.missingIn(st)
	if !last {
		printMove(env, h, todo, st)
	}
	if dry {
		fmt.Fprintln(env.Stdout, "\nNothing was copied (-dry-run).")
		return nil
	}
	if todo.empty() && last {
		return nil
	}
	if todo.empty() {
		fmt.Fprintln(env.Stdout, "\nThe new hub already holds all of it.")
		return nil
	}
	if !yes && !ask(env, "\nThis hub keeps working as it is. Copy it?") {
		return errors.New("cancelled: nothing was copied")
	}

	failed := pushRepos(ctx, env, hub, h, slices.Concat(todo.repos, todo.mirrors))
	if ctx.Err() != nil {
		return fmt.Errorf("stopped (%w): run the same command again and it goes on", ctx.Err())
	}
	if len(todo.projects)+len(todo.files)+len(todo.hosts) > 0 {
		res, err := sendFiles(ctx, env, hub, h, todo)
		if err != nil {
			return fmt.Errorf("%w (what was copied stays; running the same command again goes on)", err)
		}
		if res.SetAside != "" {
			fmt.Fprintf(env.Stdout, "The new hub held other versions of some files: they are there, in %s\n", res.SetAside)
		}
	}

	end = env.Progress().Phase("Checking the copy")
	var after hubState
	err = hub.call(ctx, env, moveStateOp, h.query(), &after)
	end()
	if err != nil {
		return err
	}
	left := h.missingIn(after)
	if len(left.mirrors) > 0 {
		fmt.Fprintf(env.Stdout, "The new hub keeps its own mirrors of origin in: %s (an edge refreshes them)\n", strings.Join(left.mirrors, ", "))
	}
	var problems []string
	for _, name := range left.repos {
		problem := "repo " + name + ": some branches or tags are different there"
		if err := failed[name]; err != nil {
			problem += ": " + err.Error()
		}
		problems = append(problems, problem)
	}
	for _, p := range left.projects {
		problems = append(problems, "project "+p.Name+": another revision is registered there")
	}
	for _, name := range left.files {
		if strings.HasPrefix(name, mailPrefix) && after.Files[name] == "" {
			continue // it arrived, and an edge already took it
		}
		problems = append(problems, "file "+name+" is different there")
	}
	if len(left.hosts) > 0 {
		problems = append(problems, "agent hosts missing there: "+strings.Join(left.hosts, ", "))
	}
	if len(problems) > 0 {
		return fmt.Errorf("the copy is not complete:\n  %s\nNo branch was overwritten there. Solve them and run the same command again", strings.Join(problems, "\n  "))
	}
	fmt.Fprintf(env.Stdout, "\nCopied and checked: %d repos, %d projects, %d files.\n", len(h.repos), len(h.projects), len(h.files))
	return nil
}

func printMove(env *module.Env, h holdings, todo pending, st hubState) {
	out := env.Stdout
	count := func(what string, left, total int) {
		if total > 0 {
			fmt.Fprintf(out, "  %-12s %d, of which %d to copy\n", what, total, left)
		}
	}
	fmt.Fprintln(out, "\nWhat this hub holds:")
	count("repos", len(todo.repos)+len(todo.mirrors), len(h.repos))
	count("projects", len(todo.projects), len(h.projects))
	count("files", len(todo.files), len(h.files))
	count("agent hosts", len(todo.hosts), len(h.hosts))
	for _, p := range h.projects {
		for _, rel := range slices.Sorted(maps.Keys(p.Values)) {
			fmt.Fprintf(out, "\n%s: its PRIVATE values (%s) go too.\n", p.Name, rel)
		}
		if len(p.Folders) > 0 {
			fmt.Fprintln(out, "They name these folders of this machine, which are copied; the values there point to the copy:")
			for _, f := range p.Folders {
				fmt.Fprintf(out, "  %s  %s  (%d files, %s)\n", f.Key, f.Path, f.Files, progress.Bytes(f.Bytes))
			}
		}
		for _, note := range p.Notes {
			fmt.Fprintf(out, "  %s\n", note)
		}
	}
	var changed []string
	for _, name := range todo.files {
		if st.Files[name] != "" {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		more := ""
		if n := len(changed) - 10; n > 0 {
			changed, more = changed[:10], fmt.Sprintf("\n  and %d more", n)
		}
		fmt.Fprintf(out, "\nThe new hub holds other versions of these files. This hub's replace them, and theirs are set aside there:\n  %s%s\n", strings.Join(changed, "\n  "), more)
	}
	if len(st.Missing) > 0 {
		fmt.Fprintln(out, "\nThe new hub lacks, to build these projects:")
		for _, m := range st.Missing {
			fmt.Fprintf(out, "  %s\n", m)
		}
	}
	fmt.Fprintln(out, "\nNot copied: waiting mailbox items (-finish takes them), containers, images, volumes, SSH keys and Maven's settings.xml.")
}

// pushRepos pushes each repo's refs without forcing any: a branch that moved on at the new hub stays as it is there. It returns
// the failures by repo; the check that follows decides whether they matter.
func pushRepos(ctx context.Context, env *module.Env, hub *newHub, h holdings, names []string) map[string]error {
	failed := map[string]error{}
	if len(names) == 0 {
		return failed
	}
	update, stop := env.Progress().Track("Copying repos")
	defer stop()
	local := gitx.New("")
	for i, name := range names {
		if ctx.Err() != nil {
			return failed
		}
		update(fmt.Sprintf("Copying repos: %d of %d, %s", i+1, len(names), name))
		if err := safe.Name("repo name", name); err != nil {
			failed[name] = err
			continue
		}
		bare := filepath.Join(filepath.FromSlash(h.lay.Repos), name+".git")
		branch, err := local.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "symbolic-ref", "--short", "HEAD")
		if err != nil || safe.Branch(branch) != nil {
			branch = "main"
		}
		if err := hub.call(ctx, env, bridge.EnsureOp, bridge.EnsureArgs{Name: name, Branch: branch}, nil); err != nil {
			failed[name] = err
			continue
		}
		if len(h.repos[name]) == 0 {
			continue
		}
		if _, err := hub.git.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "push", "--quiet", hub.repoURL(name), "refs/*:refs/*"); err != nil {
			failed[name] = err
		}
	}
	return failed
}

// sendFiles uploads the missing projects and files as one mailbox item, verified and resumable, and has the new hub place them.
func sendFiles(ctx context.Context, env *module.Env, hub *newHub, h holdings, todo pending) (installResult, error) {
	args := installArgs{Hosts: todo.hosts, Projects: map[string]string{}}
	var res installResult
	if len(todo.projects)+len(todo.files) > 0 {
		f, err := os.CreateTemp("", "gitsi-move-*.tar.gz")
		if err != nil {
			return res, err
		}
		defer os.Remove(f.Name()) // it carries private values
		defer f.Close()
		if err := packMove(f, h, todo); err != nil {
			return res, err
		}
		n, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return res, err
		}
		item, err := mailbox.NewItem(mailbox.Dir, moveItem, f, n)
		if err != nil {
			return res, err
		}
		item.Enc = mailbox.EncGzip
		conn, err := hubclient.Dial(ctx, hub.Transport, mailbox.CapDrop)
		if err != nil {
			return res, err
		}
		defer conn.Close()
		client := mailbox.NewClient(conn.RW)
		client.Abort = func() { conn.Close() }
		stored, err := client.Put(ctx, item, f, env.Progress().Transfer("Projects and files", n, "verifying on the new hub"))
		if err != nil {
			return res, err
		}
		args.Item = stored.ID
		for _, p := range todo.projects {
			args.Projects[p.Name] = p.Digest
		}
	}
	defer env.Progress().Phase("Placing the files on the new hub")()
	err := hub.call(ctx, env, moveInstallOp, args, &res)
	return res, err
}

// packMove writes projects/<name>.tar.gz and files/<name>. Without dates, the same content is the same item: a cut upload resumes.
func packMove(w io.Writer, h holdings, todo pending) error {
	z, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	t := tar.NewWriter(z)
	add := func(name string, f movedFile) error {
		header := &tar.Header{Name: name, Size: f.size, Mode: 0o600, Typeflag: tar.TypeReg}
		if f.path == "" {
			if err := t.WriteHeader(header); err != nil {
				return err
			}
			_, err := t.Write(f.data)
			return err
		}
		src, err := os.Open(f.path)
		if err != nil {
			return err
		}
		defer src.Close()
		info, err := src.Stat()
		if err != nil {
			return err
		}
		header.Size = info.Size()
		if err := t.WriteHeader(header); err != nil {
			return err
		}
		_, err = io.CopyN(t, src, info.Size())
		return err
	}
	for _, p := range todo.projects {
		if err := add("projects/"+p.Name+".tar.gz", movedFile{path: p.Archive}); err != nil {
			return err
		}
	}
	for _, name := range todo.files {
		if err := add("files/"+name, h.files[name]); err != nil {
			return err
		}
	}
	return errors.Join(t.Close(), z.Close())
}
