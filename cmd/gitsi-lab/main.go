// Command gitsi-lab runs black-box acceptance tests against disposable OpenSSH hubs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func main() { os.Exit(entry(os.Args[1:])) }

func entry(args []string) int {
	self, _ := os.Executable()
	if os.Getenv("GITSI_LAB_SSH") != "" && strings.EqualFold(filepath.Base(self), exe("ssh")) {
		return sshAdapter(args)
	}
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func sshAdapter(args []string) int {
	// OpenSSH reads the account's actual home even when HOME is overridden.
	// Interpose only in the test child's PATH to pin the disposable host key.
	c := exec.Command(os.Getenv("GITSI_LAB_SSH"), append([]string{"-F", os.Getenv("GITSI_LAB_CONFIG"), "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + os.Getenv("GITSI_LAB_KNOWN"), "-o", "GlobalKnownHostsFile=none", "-o", "IdentityAgent=none"}, args...)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if c.ProcessState != nil {
			return c.ProcessState.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func exe(s string) string {
	if runtime.GOOS == "windows" {
		return s + ".exe"
	}
	return s
}

func run(args []string) error {
	fs := flag.NewFlagSet("gitsi-lab", flag.ContinueOnError)
	mode := fs.String("mode", "local", "local, prepare or matrix")
	bin := fs.String("gitsi", exe("./gitsi"), "gitsi executable to test")
	sshd := fs.String("sshd", exe("sshd"), "OpenSSH server executable")
	dir := fs.String("state", "", "new private directory for prepare, reused by matrix")
	report := fs.String("report", "lab.json", "JSON result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()
	root := *dir
	var peers []peer
	switch *mode {
	case "local":
		var err error
		// StrictModes checks the ancestors of authorized_keys up to the user's home.
		base, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		root, err = os.MkdirTemp(base, "gitsi-lab-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(root)
		p, err := prepare(ctx, root, "127.0.0.1")
		if err != nil {
			return err
		}
		peers = []peer{p}
	case "prepare", "matrix":
		if os.Getenv("GITHUB_ACTIONS") != "true" || !filepath.IsAbs(root) {
			return errors.New("matrix needs GitHub Actions and an absolute -state")
		}
		if *mode == "prepare" {
			if err := os.Mkdir(root, 0700); err != nil {
				return err
			}
			ip, err := exec.CommandContext(ctx, "tailscale", "ip", "-4").Output()
			if err != nil {
				return err
			}
			p, err := prepare(ctx, root, strings.TrimSpace(string(ip)))
			if err != nil {
				return err
			}
			if !p.valid(runtime.GOOS) {
				return errors.New("invalid local Tailscale descriptor")
			}
			data, err := json.Marshal(p)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(root, "peer.json"), data, 0600)
		}
		original, err := os.ReadFile(filepath.Join(root, "peer.json"))
		if err != nil {
			return err
		}
		var self peer
		if err = json.Unmarshal(original, &self); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, platform := range systems {
			b, err := os.ReadFile(filepath.Join(root, platform, "peer.json"))
			if err != nil {
				return err
			}
			var p peer
			if err = json.Unmarshal(b, &p); err != nil {
				return err
			}
			if !p.valid(platform) || seen[p.IP] || platform == runtime.GOOS && p != self {
				return fmt.Errorf("invalid peer for %s", platform)
			}
			seen[p.IP] = true
			peers = append(peers, p)
		}
	default:
		return errors.New("unknown mode")
	}
	binary, err := filepath.Abs(*bin)
	if err != nil {
		return err
	}
	server, err := exec.LookPath(*sshd)
	if err != nil {
		return err
	}
	server, err = filepath.Abs(server)
	if err != nil {
		return err
	}
	return exercise(ctx, root, binary, server, *report, peers)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func ready(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: time.Second}
	for {
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			c.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", addr, err)
		case <-time.After(300 * time.Millisecond):
		}
	}
}
