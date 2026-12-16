package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type suite struct {
	ctx               context.Context
	home, binary, key string
	hub               peer
	port              int
	env               []string
	invoke            func(string, string, int, ...string) (string, error)
}

func newSuite(ctx context.Context, root, binary string, hub peer, port int) (*suite, error) {
	home := filepath.Join(root, "edge-"+hub.OS)
	cfg := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(cfg, 0700); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	shim := filepath.Join(cfg, exe("ssh"))
	if err = copyFile(self, shim); err != nil {
		return nil, err
	}
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return nil, err
	}
	known := filepath.Join(cfg, "known_hosts")
	if err = os.WriteFile(known, []byte(fmt.Sprintf("[%s]:%d %s\n", hub.IP, port, hub.Host)), 0600); err != nil {
		return nil, err
	}
	env := append(os.Environ(),
		"HOME="+home,
		"USERPROFILE="+home,
		"LOCALAPPDATA="+home,
		"XDG_CACHE_HOME="+home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH="+shim,
		"GIT_SSH_VARIANT=ssh",
		"GIT_SSH_COMMAND='"+strings.ReplaceAll(filepath.ToSlash(shim), "'", "'\\''")+"'",
		"GITSI_LAB_SSH="+ssh,
		"GITSI_LAB_CONFIG="+filepath.Join(cfg, "config"),
		"GITSI_LAB_KNOWN="+filepath.ToSlash(known),
		"PATH="+cfg+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := &suite{ctx: ctx, home: home, binary: binary, key: filepath.Join(root, "client"), hub: hub, port: port, env: env}
	return s, nil
}
func (s *suite) shell(unix, win string) string {
	if s.hub.OS == "windows" {
		return win
	}
	return unix
}
func (s *suite) call(dir, bin string, code int, args ...string) (string, error) {
	if s.invoke != nil {
		return s.invoke(dir, bin, code, args...)
	}
	ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, bin, args...)
	c.Dir = dir
	c.Env = s.env
	c.WaitDelay = 2 * time.Second
	b, err := c.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if c.ProcessState == nil || c.ProcessState.ExitCode() != code || code == 0 && err != nil {
		return "", fmt.Errorf("%s: expected exit %d, got %v: %.800s", strings.Join(args, " "), code, err, b)
	}
	return string(b), nil
}
func (s *suite) command(code int, args ...string) (string, error) {
	return s.call(s.home, s.binary, code, args...)
}

// Contract IDs are independent of the executable checks. Removing a case must
// leave a visible gap in every pair's denominator.
const minimumCoverage = 95
const catalog = `reject-wrong-key pair version-and-mailbox configured-host deny-exec enable-features
update-check live-output exit-code send-text send-binary-and-folder leave-text list-outbox
preview-text keep-copy remove-copy job-start job-reconnect job-follow job-tail job-stop
job-json watch-outbox service-tunnel service-list service-remove provider-policy
provider-register provider-list provider-remove clean-preview uninstall-preview
share discover-repo clone sync snapshot return-build-output job-artifact mirror-add
mirror-sync mirror-remove`

type check struct {
	Name    string
	Failure string `json:",omitempty"`
}
type result struct {
	Edge, Hub       string
	Planned, Passed int
	Checks          []check
	Missing         []string
	Coverage        float64
}

func (r *result) summarize() {
	seen := map[string]bool{}
	r.Passed = 0
	for _, c := range r.Checks {
		if !seen[c.Name] && c.Failure == "" {
			r.Passed++
		}
		seen[c.Name] = true
	}
	r.Missing = nil
	ids := strings.Fields(catalog)
	r.Planned = len(ids)
	for _, id := range ids {
		if !seen[id] {
			r.Missing = append(r.Missing, id)
		}
	}
	r.Coverage = 100 * float64(r.Planned-len(r.Missing)) / float64(r.Planned)
}

func (r result) ok() bool {
	return r.Planned > 0 && len(r.Checks) == r.Passed && len(r.Checks)+len(r.Missing) == r.Planned && r.Coverage >= minimumCoverage
}
func writeReport(path string, results []result) error {
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func contains(out string, err error, want ...string) error {
	if err != nil {
		return err
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			return fmt.Errorf("missing %q in %.1800s", w, out)
		}
	}
	return nil
}
func sameFile(path string, want []byte) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("content mismatch for %s", filepath.Base(path))
	}
	return nil
}

var jobPattern = regexp.MustCompile("Job ([0-9a-f]{8}) ")

func (s *suite) start(script string) (string, error) {
	out, err := s.command(0, "job", "start", script)
	if err != nil {
		return "", err
	}
	id := jobPattern.FindStringSubmatch(out)
	if id == nil {
		return "", errors.New("missing job id")
	}
	return id[1], nil
}

type scenario struct {
	name string
	run  func() error
}

func (s *suite) test() result {
	cases := s.cases()
	r := result{Edge: runtime.GOOS, Hub: s.hub.OS, Planned: len(cases)}
	for _, tc := range cases {
		if s.ctx.Err() != nil {
			break
		}
		c := check{Name: tc.name}
		if err := tc.run(); err != nil {
			c.Failure = err.Error()
			fmt.Println("FAIL", tc.name, err)
		} else {
			fmt.Println("PASS", tc.name)
		}
		r.Checks = append(r.Checks, c)
		if tc.name == "pair" && c.Failure != "" {
			break
		}
	}
	r.summarize()
	fmt.Printf("%s -> %s: %d/%d passed, %.1f%% scenario coverage\n", r.Edge, r.Hub, r.Passed, r.Planned, r.Coverage)
	return r
}

func (s *suite) cases() []scenario {
	expect := func(code int, want string, args ...string) func() error {
		return func() error { out, err := s.command(code, args...); return contains(out, err, want) }
	}
	run := func(script string) error { _, err := s.command(0, "run", script); return err }
	hub := s.shell(`"$HOME/.gitsi/gitsi"`, `& "$env:USERPROFILE/.gitsi/gitsi.exe"`)
	repo := filepath.Join(s.home, "project")
	clone := filepath.Join(s.home, "copy")
	dest := filepath.Join(s.home, "received")
	token := "gitsi-lab-42"
	var id, reply string
	rc := func(args ...string) (string, error) { return s.call(repo, s.binary, 0, args...) }
	return []scenario{
		{"reject-wrong-key", expect(13, "does not match", "setup", "edge", "-host", s.hub.IP, "-port", strconv.Itoa(s.port), "-user", s.hub.User, "-key", s.key, "-hostkey", "SHA256:"+strings.Repeat("A", 43))},
		{"pair", func() error {
			key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s.hub.Host, "ssh-ed25519 "))
			if err != nil {
				return err
			}
			sum := sha256.Sum256(key)
			out, err := s.command(0, "setup", "edge", "-host", s.hub.IP, "-port", strconv.Itoa(s.port), "-user", s.hub.User, "-key", s.key, "-hostkey", "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]))
			return contains(out, err, "Connection to the hub: OK", "Hub layout")
		}},
		{"version-and-mailbox", expect(0, "(same as this machine)", "status")},
		{"configured-host", expect(0, s.hub.IP, "config", "get", "hub.host")},
		{"deny-exec", func() error {
			if _, err := s.command(0, "policy", "set", "exec", "off"); err != nil {
				return err
			}
			out, err := s.command(15, "run", "echo "+token)
			if strings.Contains(out, token) {
				return errors.New("blocked command produced output")
			}
			return contains(out, err, "exec")
		}},
		{"enable-features", func() error {
			for _, f := range []string{"exec", "send", "take", "services"} {
				if _, err := s.command(0, "policy", "set", f, "on", "-yes"); err != nil {
					return err
				}
			}
			return nil
		}},
		{"update-check", func() error {
			if runtime.GOOS == s.hub.OS {
				return expect(0, "up to date", "update", "-check")()
			}
			// The fixture publishes only its native binary. Never offer the wrong OS to the edge.
			return expect(14, "publishes no gitsi", "update", "-check")()
		}},
		{"live-output", expect(0, token, "run", "echo "+token)},
		{"exit-code", expect(7, "", "run", "exit 7")},
		{"send-text", func() error {
			if _, err := s.command(0, "send", "-text", token); err != nil {
				return err
			}
			return expect(0, token, "run", hub+" take -show 1")()
		}},
		{"send-binary-and-folder", func() error {
			blob := bytes.Repeat([]byte{0, 1, 255, 13, 10}, 500000)
			folder := filepath.Join(s.home, "tree")
			if err := os.MkdirAll(filepath.Join(folder, "sub"), 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(folder, "sub", "note.txt"), []byte(token), 0600); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(s.home, "payload.bin"), blob, 0600); err != nil {
				return err
			}
			if _, err := s.command(0, "send", "payload.bin", "tree"); err != nil {
				return err
			}
			home := s.shell(`"$HOME"`, `"$env:USERPROFILE"`)
			if err := run(hub + " take -dir " + home); err != nil {
				return err
			}
			if err := run(hub + " send " + s.shell(`"$HOME/payload.bin" "$HOME/tree"`, `"$env:USERPROFILE/payload.bin" "$env:USERPROFILE/tree"`)); err != nil {
				return err
			}
			if _, err := s.command(0, "take", "-dir", dest); err != nil {
				return err
			}
			return errors.Join(sameFile(filepath.Join(dest, "payload.bin"), blob), sameFile(filepath.Join(dest, "tree", "sub", "note.txt"), []byte(token)))
		}},
		{"leave-text", func() error { return run(hub + " send -text " + token + " -name reply.txt") }},
		{"list-outbox", func() error { // the number take -list shows: an item keeps it while it lives, whatever came before
			out, err := s.command(0, "take", "-list")
			if err != nil {
				return err
			}
			for _, line := range strings.Split(out, "\n") {
				if n, _, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "["), "]"); ok && strings.Contains(line, "reply.txt") {
					reply = n
					return nil
				}
			}
			return fmt.Errorf("take -list does not show reply.txt:\n%s", out)
		}},
		{"preview-text", func() error { return expect(0, token, "take", "-show", reply)() }},
		{"keep-copy", func() error {
			if err := expect(0, token, "take", "-keep", reply, "-dir", dest)(); err != nil {
				return err
			}
			return expect(0, "reply.txt", "take", "-list")()
		}},
		{"remove-copy", func() error {
			if _, err := s.command(0, "take", "-rm", reply); err != nil {
				return err
			}
			out, err := s.command(0, "take", "-list")
			if strings.Contains(out, "reply.txt") {
				return errors.New("removed item remains")
			}
			return err
		}},
		{"job-start", func() error {
			var err error
			id, err = s.start(s.shell("echo first; sleep 1; echo last; exit 5", "Write-Output first; Start-Sleep 1; Write-Output last; exit 5"))
			return err
		}},
		{"job-reconnect", func() error {
			if id == "" {
				return errors.New("no job")
			}
			return expect(0, id, "job", "ls")()
		}},
		{"job-follow", func() error {
			out, err := s.command(0, "job", "logs", id, "-f")
			return contains(out, err, "first", "last", "exit code 5")
		}},
		{"job-tail", func() error {
			out, err := s.command(0, "job", "logs", id, "-tail", "1")
			if strings.Contains(out, "first") {
				return errors.New("unexpected first line")
			}
			return contains(out, err, "last")
		}},
		{"job-stop", func() error {
			j, err := s.start(s.shell("sleep 60", "$child = Start-Process ping.exe -ArgumentList '-n 60 127.0.0.1' -WindowStyle Hidden -PassThru; Write-Output ('CHILD=' + $child.Id)"))
			if err != nil {
				return err
			}
			var child string
			if s.hub.OS == "windows" {
				deadline := time.Now().Add(10 * time.Second)
				for child == "" && time.Now().Before(deadline) {
					out, err := s.command(0, "job", "logs", j)
					if err != nil {
						return err
					}
					for _, word := range strings.Fields(out) {
						pid, ok := strings.CutPrefix(word, "CHILD=")
						if n, err := strconv.Atoi(pid); ok && err == nil && n > 0 {
							child = pid
						}
					}
				}
				if child == "" {
					return errors.New("job did not report its child process")
				}
			}
			if err := expect(0, "stopped", "job", "stop", j)(); err != nil {
				return err
			}
			if child != "" {
				return expect(0, "child-ended", "run", "try { Wait-Process -Id "+child+" -Timeout 5 -ErrorAction Stop } catch { if (Get-Process -Id "+child+" -ErrorAction SilentlyContinue) { exit 1 } }; Write-Output child-ended")()
			}
			return nil
		}},
		{"job-json", func() error {
			out, err := s.command(0, "--json", "job", "ls")
			if err != nil {
				return err
			}
			var jobs []struct{ ID, State, Exit string }
			if err := json.Unmarshal([]byte(out), &jobs); err != nil {
				return err
			}
			for _, j := range jobs {
				if j.ID == id && j.State == "exited" && j.Exit == "5" {
					return nil
				}
			}
			return errors.New("finished job absent from JSON")
		}},
		{"watch-outbox", func() error {
			return s.live([]string{"watch"}, func(ctx context.Context, log string) error {
				if err := waitOutput(ctx, log, "listening to the hub"); err != nil {
					return err
				}
				if err := run(hub + " send -text notice -name notice.txt"); err != nil {
					return err
				}
				return waitOutput(ctx, log, "arrived in the outbox: notice.txt")
			})
		}},
		{"service-tunnel", s.tunnel},
		{"service-list", expect(0, "lab", "svc", "ls")},
		{"service-remove", expect(0, "Removed: lab", "svc", "rm", "lab")},
		{"provider-policy", expect(15, "gateway", "provider", "add", "lab", "--", "echo", "lab")},
		{"provider-register", func() error {
			if _, err := s.command(0, "policy", "set", "gateway", "on", "-yes"); err != nil {
				return err
			}
			return expect(0, "lab: echo lab", "provider", "add", "lab", "--", "echo", "lab")()
		}},
		{"provider-list", expect(0, "lab: echo lab", "provider", "ls")},
		{"provider-remove", func() error {
			if _, err := s.command(0, "provider", "rm", "lab"); err != nil {
				return err
			}
			out, err := s.command(0, "provider", "ls")
			if strings.Contains(out, "lab: echo lab") {
				return errors.New("provider remains")
			}
			return err
		}},
		{"clean-preview", expect(0, "[]", "--json", "clean", "-dry-run")},
		{"uninstall-preview", expect(0, "It keeps", "uninstall", "-dry-run")},
		{"share", func() error {
			if err := os.Mkdir(repo, 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte(token), 0600); err != nil {
				return err
			}
			for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=lab", "-c", "user.email=lab@example.invalid", "commit", "-qm", "seed"}} {
				if _, err := s.call(repo, "git", 0, args...); err != nil {
					return err
				}
			}
			_, err := rc("repo", "share", "-yes")
			return err
		}},
		{"discover-repo", expect(0, "project", "repo", "list")},
		{"clone", func() error {
			if _, err := s.command(0, "repo", "get", "project", "-dest", clone); err != nil {
				return err
			}
			return sameFile(filepath.Join(clone, "sample.txt"), []byte(token))
		}},
		{"sync", func() error { _, err := rc("repo", "sync"); return err }},
		{"snapshot", func() error {
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("uncommitted"), 0600); err != nil {
				return err
			}
			out, err := rc("run", "-repo", s.shell("cat sample.txt", "Get-Content sample.txt"))
			return contains(out, err, "uncommitted")
		}},
		{"return-build-output", func() error {
			if _, err := rc("run", "-repo", "-get", "result.txt", s.shell("cp sample.txt result.txt", "Copy-Item sample.txt result.txt")); err != nil {
				return err
			}
			return sameFile(filepath.Join(s.home, "Downloads", "gitsi", "result.txt"), []byte("uncommitted"))
		}},
		{"job-artifact", func() error {
			out, err := rc("job", "start", "-repo", s.shell("cp sample.txt artifact.txt", "Copy-Item sample.txt artifact.txt"))
			if err != nil {
				return err
			}
			m := jobPattern.FindStringSubmatch(out)
			if m == nil {
				return errors.New("no job ID")
			}
			if err := expect(0, "exit code 0", "job", "logs", m[1], "-f")(); err != nil {
				return err
			}
			if _, err := s.command(0, "job", "get", m[1], "artifact.txt"); err != nil {
				return err
			}
			return sameFile(filepath.Join(s.home, "Downloads", "gitsi", "artifact.txt"), []byte("uncommitted"))
		}},
		{"mirror-add", func() error {
			if _, err := s.call(s.home, "git", 0, "config", "--global", "url."+filepath.ToSlash(repo)+".insteadOf", "https://origin.test/project"); err != nil {
				return err
			}
			if _, err := s.call(s.home, "git", 0, "config", "--global", "protocol.file.allow", "always"); err != nil {
				return err
			}
			_, err := s.command(0, "mirror", "add", "replica", "https://origin.test/project", "-branch", "main")
			return err
		}},
		{"mirror-sync", func() error {
			if _, err := s.command(0, "mirror", "sync"); err != nil {
				return err
			}
			return expect(0, "replica", "run", hub+" mirror ls")()
		}},
		{"mirror-remove", func() error {
			if _, err := s.command(0, "mirror", "rm", "replica"); err != nil {
				return err
			}
			out, err := s.command(0, "mirror", "ls")
			if strings.Contains(out, "replica") {
				return errors.New("mirror remains")
			}
			return err
		}},
	}
}
