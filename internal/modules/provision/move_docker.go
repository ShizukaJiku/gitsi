package provision

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/par"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// The devstack's part of `gitsi move here` (docs/DECISIONS.md, D57): the images its containers run go to the new hub while the old
// one works, the containers stop once it handed over, and the stack starts there again. Volumes are not moved.

const (
	moveImagesOp   = "setup.move-images"
	loadImagesName = "__load-images"
)

// runDocker runs the docker of this machine. A variable for tests.
var runDocker = func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	cmd := procx.Background(exec.CommandContext(ctx, "docker", args...))
	var errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w: %s", args[0], err, watch.Printable(strings.TrimSpace(errb.String()), 500))
	}
	return nil
}

func dockerOut(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	err := runDocker(ctx, nil, &out, args...)
	return strings.TrimSpace(out.String()), err
}

// ownDocker fails when the docker of this machine is another one's: `gitsi docker` leaves the hub's selected.
func ownDocker(ctx context.Context) error {
	if name, err := dockerOut(ctx, "context", "show"); err == nil && name == dockercli.ContextName {
		return errors.New("its docker commands go to the hub, not to its own Docker. Choose its own there: docker context ls, and docker context use <name>")
	}
	return nil
}

// stackContainer is a running container of a devstack.
type stackContainer struct{ name, project, image string }

// stackContainers are the running ones whose Compose file is in a project's folder. Without Docker, or with its engine stopped,
// nothing runs.
func stackContainers(ctx context.Context, root string) (list []stackContainer) {
	out, err := dockerOut(ctx, "ps", "--format", "{{.Names}}\t{{.Label \"com.docker.compose.project.working_dir\"}}\t{{.Image}}")
	if err != nil {
		return nil
	}
	for line := range strings.Lines(out) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) != 3 || f[1] == "" {
			continue
		}
		rel, err := filepath.Rel(root, filepath.FromSlash(f[1]))
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		project, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		list = append(list, stackContainer{f[0], project, f[2]})
	}
	return list
}

// imageName leaves out what docker save cannot bring back under its name: an ID, or a digest, which is pulled again.
var imageName = regexp.MustCompile(`^[a-z0-9][A-Za-z0-9._/:-]{0,300}$`)
var imageID = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

func movableImages(list []stackContainer) (names []string) {
	for _, c := range list {
		if imageName.MatchString(c.image) && !imageID.MatchString(c.image) && !slices.Contains(names, c.image) {
			names = append(names, c.image)
		}
	}
	slices.Sort(names)
	return names
}

// localImage is an image of this machine. Its ID depends on how its Docker stores images, so two machines compare Sum.
type localImage struct {
	ID  string `json:"id"`
	Sum string `json:"sum"`
}

func localImages(ctx context.Context, names []string) (map[string]localImage, error) {
	var mu sync.Mutex
	found := map[string]localImage{}
	err := par.Each(ctx, 4, len(names), func(ctx context.Context, i int) error {
		out, err := dockerOut(ctx, "image", "inspect", "--format",
			"{{.Id}} {{json .Created}} {{json .RootFS}} {{json .Config}}", names[i])
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such image") {
			return nil
		}
		if err != nil {
			return err
		}
		if id, rest, ok := strings.Cut(out, " "); ok {
			sum := sha256.Sum256([]byte(rest))
			mu.Lock()
			defer mu.Unlock()
			found[names[i]] = localImage{id, hex.EncodeToString(sum[:])}
		}
		return nil
	})
	return found, err
}

// imagesArgs ask a reserve which of these images it holds and, once they are there, to record their builds.
type imagesArgs struct {
	Names  []string                                   `json:"names,omitempty"`
	Builds map[string]map[string]devstack.BuildRecord `json:"builds,omitempty"` // project -> component
}

type imagesState struct {
	Engine bool                  `json:"engine"` // Docker runs there
	Memory int64                 `json:"memory,omitempty"`
	Images map[string]localImage `json:"images,omitempty"`
}

// engineMemory is what the containers of this machine can use; an error when Docker does not run.
func engineMemory(ctx context.Context) (int64, error) {
	out, err := dockerOut(ctx, "info", "--format", "{{.MemTotal}}")
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(out, 10, 64)
	if err == nil && n <= 0 {
		err = errors.New("its engine does not run")
	}
	return n, err
}

func hubMoveImages(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a imagesArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	for _, name := range a.Names {
		if !imageName.MatchString(name) {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: fmt.Sprintf("invalid image %q", name)}
		}
	}
	for project := range a.Builds {
		if err := errors.Join(safe.FileName(project), safe.Name("project", project)); err != nil {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
		}
	}
	if err := ownDocker(ctx); err != nil {
		return nil, &hubop.Error{Code: hubop.CodeFailed, Message: "the machine that would be the hub: " + err.Error()}
	}
	var st imagesState
	var err error
	if st.Memory, err = engineMemory(ctx); err != nil {
		return st, nil
	}
	st.Engine = true
	if st.Images, err = localImages(ctx, a.Names); err != nil || len(a.Builds) == 0 {
		return st, err
	}
	if env.Config.Role == config.RoleHub {
		return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is the hub: its builds are its own"}
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	at, err := placesOf(env.Config, lay)
	if err != nil {
		return nil, err
	}
	for project, builds := range a.Builds {
		work := filepath.Join(at.devstack, project)
		if !exists(work) {
			continue
		}
		here := map[string]devstack.BuildRecord{}
		for component, b := range builds {
			if im, ok := st.Images[b.Image]; ok {
				b.Image = im.ID
				here[component] = b
			}
		}
		if err := devstack.BringBuilds(work, here); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// loadImages is `gitsi __load-images`: it gives Docker the images that come on the standard input.
func loadImages(ctx context.Context, env *module.Env, args []string) error {
	if len(args) != 0 || env.Config.Role == config.RoleHub || env.Config.Reserve.Host == "" {
		return errors.New("only a machine prepared to be the hub takes images")
	}
	z, err := gzip.NewReader(proto.NewArmorReader(env.Stdin))
	if err != nil {
		return err
	}
	return runDocker(ctx, z, io.Discard, "load")
}

// sendImages copies them in one stream, where the layers they share go once.
// shortcut: a cut starts over, and base layers the other machine has go again; send by layers if it proves slow.
func (w *hubMove) sendImages(ctx context.Context, names []string) error {
	c, ok := w.hub.Transport.(transport.Caller)
	if !ok {
		return errors.New("this connection cannot carry images")
	}
	if err := safe.Path("hub binary", w.hub.lay.Binary); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, pw := io.Pipe()
	saved := make(chan error, 1)
	go func() {
		lines := bufio.NewWriterSize(proto.NewArmorWriter(pw), 256<<10)
		z, _ := gzip.NewWriterLevel(lines, gzip.BestSpeed)
		err := runDocker(ctx, nil, z, append([]string{"save"}, names...)...)
		if err == nil {
			err = errors.Join(z.Close(), lines.Flush())
		}
		pw.CloseWithError(err) // the gzip stream has no end then, so the other machine refuses it
		saved <- err
	}()
	var diag bytes.Buffer
	code, err := c.Call(ctx, transport.Invoke(transport.OSOf(c), w.hub.lay.Binary, loadImagesName), r, io.Discard, &diag)
	r.CloseWithError(errors.New("the other machine stopped reading"))
	cancel()
	serr := <-saved
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the images could not be copied: %s (here: %v)", watch.Printable(strings.TrimSpace(diag.String()), 500), serr)
	}
	return serr
}

// stacks are the projects with containers running here, and the images those use.
func (w *hubMove) stacks(ctx context.Context) (stacks []devstack.Stack, images []string, err error) {
	if err := ownDocker(ctx); err != nil {
		return nil, nil, fmt.Errorf("the hub: %w", err)
	}
	root := devstack.Root(w.lay.Home)
	list := stackContainers(ctx, root)
	seen := map[string]bool{}
	for _, c := range list {
		if seen[c.project] {
			continue
		}
		seen[c.project] = true
		s, ok, err := devstack.Deployed(filepath.Join(root, c.project))
		if err != nil {
			return nil, nil, err
		}
		if ok {
			stacks = append(stacks, s)
		}
	}
	slices.SortFunc(stacks, func(a, b devstack.Stack) int { return strings.Compare(a.Project, b.Project) })
	return stacks, movableImages(list), nil
}

// lackingImages are the ones here that the other machine does not hold the same.
func (w *hubMove) lackingImages(ctx context.Context, names []string) (lack []string, here map[string]localImage, there imagesState, err error) {
	if here, err = localImages(ctx, names); err != nil {
		return nil, nil, there, err
	}
	have := slices.Sorted(maps.Keys(here))
	if err := w.hub.call(ctx, w.env, moveImagesOp, imagesArgs{Names: have}, &there); err != nil {
		return nil, nil, there, err
	}
	for _, name := range have {
		if there.Images[name].Sum != here[name].Sum {
			lack = append(lack, name)
		}
	}
	return lack, here, there, nil
}

// errNoDocker: the stack could not start on the other machine.
var errNoDocker = errors.New("a devstack is running on the hub, and Docker does not run on the machine that would be the hub. Start Docker there, or stop the stack on the hub: gitsi devstack stop")

// copyImages leaves there the images of what runs here, and the record of their builds so that they are not built again.
func (w *hubMove) copyImages(ctx context.Context) error {
	stacks, names, err := w.stacks(ctx)
	if err != nil || len(names) == 0 {
		return err
	}
	lack, here, there, err := w.lackingImages(ctx, names)
	if err != nil {
		return err
	}
	if !there.Engine {
		return errNoDocker
	}
	if len(lack) > 0 {
		if err := w.step(fmt.Sprintf("copying %d Docker images, with the hub working", len(lack))); err != nil {
			return err
		}
		if err := w.sendImages(ctx, lack); err != nil {
			return err
		}
	}
	byID := map[string]string{}
	for name, im := range here {
		byID[im.ID] = name
	}
	args := imagesArgs{Names: slices.Sorted(maps.Keys(here)), Builds: map[string]map[string]devstack.BuildRecord{}}
	for _, s := range stacks {
		records, err := devstack.BuildRecords(filepath.Join(devstack.Root(w.lay.Home), s.Project))
		if err != nil {
			return err
		}
		builds := map[string]devstack.BuildRecord{}
		for component, b := range records {
			if name := byID[b.Image]; name != "" {
				b.Image = name
				builds[component] = b
			}
		}
		if len(builds) > 0 {
			args.Builds[s.Project] = builds
		}
	}
	return w.hub.call(ctx, w.env, moveImagesOp, args, nil)
}

// stopStacks stops the containers of this machine's devstacks once it is not the hub: before that, a move that fails would leave the
// hub without them. They are not removed, and their volumes stay.
func (w *hubMove) stopStacks(ctx context.Context, root string) error {
	if err := ownDocker(ctx); err != nil {
		return err
	}
	var names []string
	for _, c := range stackContainers(ctx, root) {
		names = append(names, c.name)
	}
	if len(names) == 0 {
		return nil
	}
	_, err := dockerOut(ctx, append([]string{"stop"}, names...)...)
	return err
}

// upCommand is how a stack is started again.
func upCommand(s devstack.Stack) []string {
	args := []string{"devstack", "up", "--project", s.Project, "--env", s.Environment}
	for _, service := range s.Services {
		args = append(args, "--service", service)
	}
	return args
}

// runSelf runs another gitsi command on this machine, on the same terminal. A variable for tests.
var runSelf = func(ctx context.Context, env *module.Env, args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = env.Stdin, env.Stdout, env.Stderr
	return cmd.Run()
}

// startStacks starts here, once this machine is the hub, what ran on the other one. The hub changed already: a stack that does not
// start is told, not an error of the move.
func startStacks(ctx context.Context, env *module.Env, stacks []devstack.Stack) {
	for _, s := range stacks {
		args := upCommand(s)
		command := watch.Printable("gitsi "+strings.Join(args, " "), 2000)
		if s.Edge {
			fmt.Fprintf(env.Stdout, "  %s uses destinations of an edge. Start it on that edge:\n    %s\n", watch.Printable(s.Project, 100), command)
			continue
		}
		fmt.Fprintf(env.Stdout, "\nStarting %s here\n", watch.Printable(s.Project, 100))
		if len(s.Own) > 0 {
			fmt.Fprintf(env.Stdout, "  %s ran a version of its own (devstack debug or a worktree), which stays on the other machine: it starts with the commit of its repository\n", watch.Printable(strings.Join(s.Own, ", "), 500))
		}
		if err := runSelf(ctx, env, args); err != nil {
			fmt.Fprintf(env.Stdout, "  %s did not start (%v). To try again:\n    %s\n", watch.Printable(s.Project, 100), err, command)
		}
	}
}
