package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// installable are the agents that are one self-contained executable, so that copying it installs it.
// shortcut: codex's official package has several files; add it when someone needs it on an edge.
var installable = []string{"claude"}

// agentOp tells the edge where the hub's own copy of an agent is.
const agentOp = "agent.binary"

type agentArgs struct {
	Name string `json:"name"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type agentBinary struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// HubOps are the operations the hub serves for this module (docs/HUB-OPS.md).
func (mod) HubOps() []module.HubOp {
	return []module.HubOp{{Name: agentOp, Feature: policy.Egress, Run: hubAgent}}
}

// localAgent is where an agent is installed for this user: the folder of Claude Code's own installer, so that it updates itself
// there.
func localAgent(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(home, ".local", "bin", name), nil
}

// lookProgram finds what the user wants to run. An agent that was just installed is found also in the terminals that were open
// before, whose PATH does not have its folder yet.
func lookProgram(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil || !known(name) {
		return p, err
	}
	if p, lerr := localAgent(name); lerr == nil {
		if _, lerr = os.Stat(p); lerr == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w\n  -> to bring the hub's: gitsi agent install %s", err, name)
}

func known(name string) bool {
	for _, n := range installable {
		if n == name {
			return true
		}
	}
	return false
}

// hubAgent is agent.binary on the hub: the agent its user has installed now, so nothing has to be published.
func hubAgent(_ context.Context, _ *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a agentArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if !known(a.Name) { // only these: an edge does not get to ask for any program
		return nil, fmt.Errorf("the hub does not share %q (it shares: %s)", a.Name, strings.Join(installable, ", "))
	}
	if a.OS != runtime.GOOS || a.Arch != runtime.GOARCH {
		return nil, fmt.Errorf("the hub's %s is for %s/%s and this edge is %s/%s", a.Name, runtime.GOOS, runtime.GOARCH, a.OS, a.Arch)
	}
	p, err := localAgent(a.Name)
	if err == nil {
		_, err = os.Stat(p)
	}
	if err != nil {
		if p, err = exec.LookPath(a.Name); err != nil {
			return nil, fmt.Errorf("%s is not installed on the hub", a.Name)
		}
	}
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(p), ".exe") {
		return nil, fmt.Errorf("the hub's %s is a launcher (%s), not the program itself: install it there with its official installer", a.Name, p)
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	sum, err := install.FileSHA256(p)
	if err != nil {
		return nil, err
	}
	return agentBinary{Path: filepath.ToSlash(p), SHA256: sum, Size: st.Size()}, nil
}

// Variables for tests.
var (
	pathKey  = dockercli.UserPathKey
	tryAgent = func(ctx context.Context, path string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute) // a security scan of a file this big takes its time
		defer cancel()
		out, err := procx.Background(exec.CommandContext(ctx, path, "--version")).Output()
		return strings.TrimSpace(string(out)), err
	}
)

func installCmd(ctx context.Context, env *module.Env, args []string) error {
	fset := module.NewFlagSet("agent install", env.Stderr)
	rest, err := module.ParseInterleaved(fset, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || !known(rest[0]) {
		return errors.New("usage: gitsi agent install <" + strings.Join(installable, "|") + ">")
	}
	name := rest[0]
	f, ok := env.Transport.(transport.Fetcher)
	if !ok {
		return errors.New("the transport cannot download files")
	}
	local, err := localAgent(name)
	if err != nil {
		return err
	}

	endAsk := env.Progress().Phase("Asking the hub")
	var bin agentBinary
	err = env.CallHub(ctx, agentOp, agentArgs{Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH}, &bin, nil)
	endAsk()
	if err != nil {
		return err
	}
	if err := safe.Path("path on the hub", bin.Path); err != nil {
		return err
	}
	if len(bin.SHA256) != 64 || bin.Size <= 0 {
		return errors.New("the hub announced an invalid hash or size; nothing was installed")
	}

	if cur, err := install.FileSHA256(local); err == nil && cur == bin.SHA256 {
		fmt.Fprintf(env.Stdout, "%s: already the hub's\n", local)
	} else {
		version, err := download(ctx, env, f, bin, name, local)
		if err != nil {
			return err
		}
		_ = policy.Audit(env.Config.Policy, "agent.install", fmt.Sprintf("%s sha256=%s size=%d", name, bin.SHA256, bin.Size))
		fmt.Fprintf(env.Stdout, "Installed %s: %s (SHA256 %s)\n", local, version, progress.ShortDigest(bin.SHA256))
	}

	dir := filepath.Dir(local)
	if runtime.GOOS == "windows" {
		added, err := dockercli.AddToUserPath(ctx, pathKey, dir)
		if err != nil {
			return err
		}
		if added {
			fmt.Fprintf(env.Stdout, "Account PATH: added %s (new terminals find '%s')\n", dir, name)
		}
	} else if _, err := exec.LookPath(name); err != nil {
		fmt.Fprintf(env.Stdout, "%s is not in your PATH: add it in your shell's profile to run '%s' on its own\n", dir, name)
	}
	fmt.Fprintf(env.Stdout, "Start it with: gitsi agent chat -- %s\n", name)
	return nil
}

// download brings the hub's binary, and puts it in place only once its hash matches and it runs. It returns the agent's version.
func download(ctx context.Context, env *module.Env, f transport.Fetcher, bin agentBinary, name, local string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return "", err
	}
	// its own folder, next to the destination: the name must stay an .exe to try it, and the final rename must not cross disks
	dir, err := os.MkdirTemp(filepath.Dir(local), ".gitsi-install-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, filepath.Base(local))

	var end func()
	cb := env.Progress().Transfer("Downloading "+name, bin.Size, "verifying")
	if cb == nil {
		end = env.Progress().Phase("Downloading " + name)
	} else {
		end = install.WatchSize(tmp, bin.Size, cb)
	}
	err = f.Fetch(ctx, bin.Path, tmp)
	end()
	if err != nil {
		return "", err
	}
	if cb != nil {
		cb(bin.Size, bin.Size)
	}
	got, err := install.FileSHA256(tmp)
	if err != nil {
		return "", fmt.Errorf("the download could not be read (removed by an antivirus?): %w", err)
	}
	if got != bin.SHA256 {
		return "", errors.New("the downloaded hash does not match; nothing was installed. If the hub's copy was being updated, run it again")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	version, err := tryAgent(ctx, tmp)
	if err != nil {
		return "", fmt.Errorf("the hub's %s does not run on this machine; nothing was installed: %w", name, err)
	}
	if _, err := os.Lstat(local); errors.Is(err, fs.ErrNotExist) {
		return version, os.Rename(tmp, local)
	}
	return version, install.Replace(local, tmp) // it may be running
}
