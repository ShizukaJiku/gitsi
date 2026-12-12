//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func tool(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAdapterExitAndPin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GITSI_LAB_SSH", filepath.Join(dir, "absent"))
	if sshAdapter(nil) == 0 {
		t.Fatal("missing ssh")
	}
	t.Setenv("GITSI_LAB_SSH", tool(t, dir, "client", `case "$*" in *StrictHostKeyChecking=yes*GlobalKnownHostsFile=none*IdentityAgent=none*hello) exit 0;; *) exit 17;; esac`))
	if sshAdapter([]string{"hello"}) != 0 || sshAdapter([]string{"other"}) != 17 {
		t.Fatal("lost arguments or exit status")
	}
	if entry([]string{"-help"}) != 0 || entry([]string{"bad"}) == 0 {
		t.Fatal("exit status")
	}
}

func TestFederatedPreparation(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "lab")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	args := []string{"-mode", "prepare", "-state", root}
	tool(t, dir, "tailscale", "echo 100.64.0.1")
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if run(args) == nil {
		t.Fatal("state reuse")
	}
	b, err := os.ReadFile(filepath.Join(root, "peer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var me peer
	if err := json.Unmarshal(b, &me); err != nil || !me.valid(runtime.GOOS) || strings.Contains(string(b), "PRIVATE") {
		t.Fatal("invalid public identity")
	}
	for i, platform := range systems {
		q := me
		q.OS = platform
		if platform != runtime.GOOS {
			q.IP = []string{"100.64.0.2", "100.64.0.3", "100.64.0.4"}[i]
		}
		data, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(root, platform)
		if err = os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(d, "peer.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Stop before starting a network service.
	if err = run([]string{"-mode", "matrix", "-state", root, "-sshd", "absent-server"}); err == nil || !strings.Contains(err.Error(), "absent-server") {
		t.Fatal(err)
	}
	for i, script := range []string{"exit 1", "echo 127.0.0.1", "echo 100.64.0.1"} {
		tool(t, dir, "tailscale", script)
		if i == 2 {
			tool(t, dir, "ssh-keygen", "exit 1")
		}
		if run([]string{"-mode", "prepare", "-state", filepath.Join(t.TempDir(), "new")}) == nil {
			t.Fatal("accepted failed setup")
		}
	}
}

func TestFailClosedOnBadKeys(t *testing.T) {
	tools := t.TempDir()
	t.Setenv("PATH", tools)
	for _, script := range []string{"exit 1", "exit 0", `while [ "$1" != "-f" ]; do shift; done; echo bad > "$2.pub"`} {
		tool(t, tools, "ssh-keygen", script)
		if _, err := prepare(context.Background(), t.TempDir(), "127.0.0.1"); err == nil {
			t.Fatal("accepted malformed key")
		}
	}
	if run(nil) == nil {
		t.Fatal("local without keygen")
	}
	t.Setenv("HOME", filepath.Join(t.TempDir(), "missing"))
	if run(nil) == nil {
		t.Fatal("missing home")
	}
	t.Setenv("HOME", "")
	if run(nil) == nil {
		t.Fatal("empty home")
	}
}

func TestHubSetupErrors(t *testing.T) {
	ctx := context.Background()
	p := peer{OS: runtime.GOOS, User: "lab"}
	src := tool(t, t.TempDir(), "gitsi", "exit 1")
	for _, bad := range []string{".gitsi/config.json", "authorized_keys", "sshd_config", ".gitsi/gitsi"} {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "hub-"+p.OS, bad), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := startHub(ctx, root, src, "absent", p, p, 1); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err := startHub(ctx, src, src, "absent", p, p, 1); err == nil {
		t.Fatal("non-directory")
	}
	if err := exercise(ctx, t.TempDir(), src, "absent", src, []peer{p}); err == nil {
		t.Fatal("missing sshd")
	}
	if _, err := startHub(ctx, filepath.Join(t.TempDir(), "bad%"), src, "absent", p, p, 1); err == nil {
		t.Fatal("unsafe path")
	}
	if _, err := newSuite(ctx, src, src, p, 1); err == nil {
		t.Fatal("bad parent")
	}
	for _, name := range []string{"ssh", "known_hosts"} {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "edge-"+p.OS, ".ssh", name), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := newSuite(ctx, root, src, p, 1); err == nil {
			t.Fatal(name)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := newSuite(ctx, t.TempDir(), src, p, 1); err == nil {
		t.Fatal("missing ssh")
	}
}

func TestLiveTimeouts(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := suite{ctx: ctx, home: dir, binary: tool(t, dir, "silent", "exit 0")}
	s.invoke = func(string, string, int, ...string) (string, error) { return "", nil }
	for _, id := range []string{"watch-outbox", "service-tunnel"} {
		if scenarioByName(t, &s, id)() == nil {
			t.Fatal(id)
		}
	}
	s.ctx = context.Background()
	s.binary = tool(t, dir, "notice", "echo 'listening to the hub'")
	s.invoke = func(string, string, int, ...string) (string, error) { return "", context.Canceled }
	if err := scenarioByName(t, &s, "watch-outbox")(); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestUnresponsiveServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	script := tool(t, dir, "server", "exit 1")
	p := peer{OS: runtime.GOOS, User: "tester"}
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	if _, err := startHub(ctx, dir, script, script, p, p, 0); err == nil {
		t.Fatal("unresponsive server accepted")
	}
}
