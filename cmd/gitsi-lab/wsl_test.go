package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// TestWindowsToWSL runs an actual Windows edge against Ubuntu on the same PC.
// Only public descriptors pass through WSL's stdio. The Linux test executable
// and Linux gitsi must be in the same directory.
func TestWindowsToWSL(t *testing.T) {
	helper := os.Getenv("GITSI_LAB_WSL_HELPER")
	if runtime.GOOS != "windows" || helper == "" {
		t.Skip("opt-in Windows to WSL integration")
	}
	bin, err := filepath.Abs(filepath.Join("..", "..", "gitsi.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if name := os.Getenv("GITSI_LAB_WINDOWS_BIN"); name != "" {
		bin = name
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal(err)
	}
	distro := os.Getenv("GITSI_LAB_WSL_DISTRO")
	if distro == "" {
		distro = "Ubuntu"
	}
	server := os.Getenv("GITSI_LAB_WSL_SSHD")
	if server == "" {
		server = "/usr/sbin/sshd"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	root := t.TempDir()
	edge, err := prepare(ctx, root, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distro, "--exec", "env", "GITSI_LAB_WSL_HUB=1", "GITSI_LAB_WSL_SSHD="+server, helper, "-test.run=^TestWSLHub$")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	if err = json.NewEncoder(input).Encode(edge); err != nil {
		t.Fatal(err)
	}
	var hub peer
	if err = json.NewDecoder(output).Decode(&hub); err != nil {
		t.Fatal("WSL hub did not start:", err)
	}
	if hub.OS != "linux" || hub.IP != "127.0.0.1" || !account.MatchString(hub.User) || !publicKey.MatchString(hub.Host) {
		t.Fatal("unexpected WSL descriptor")
	}
	port := portFor(hub.OS)
	wait, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	if err = ready(wait, hub.IP+":"+strconv.Itoa(port)); err != nil {
		t.Fatal(err)
	}
	s, err := newSuite(ctx, root, bin, hub, port)
	if err != nil {
		t.Fatal(err)
	}
	r := s.test()
	if path := os.Getenv("GITSI_LAB_REPORT"); path != "" {
		if err := writeReport(path, []result{r}); err != nil {
			t.Fatal(err)
		}
	}
	if !r.ok() {
		t.Fatal("Windows to WSL checks failed")
	}
}

func TestWSLHub(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("GITSI_LAB_WSL_HUB") != "1" {
		t.Skip("only started by the Windows test")
	}
	if err := wslHub(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		t.Fatal(err)
	}
}

func wslHub() error {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	defer cancel()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	base, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp(base, "gitsi-wsl-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	var edge peer
	in := json.NewDecoder(os.Stdin)
	if err = in.Decode(&edge); err != nil {
		return err
	}
	if edge.OS != "windows" || !publicKey.MatchString(edge.Client) {
		return fmt.Errorf("invalid edge identity")
	}
	hub, err := prepare(ctx, root, "127.0.0.1")
	if err != nil {
		return err
	}
	stop, err := startHub(ctx, root, filepath.Join(filepath.Dir(self), "gitsi"), os.Getenv("GITSI_LAB_WSL_SSHD"), hub, edge, portFor("linux"))
	if err != nil {
		return err
	}
	defer stop()
	if err = json.NewEncoder(os.Stdout).Encode(hub); err != nil {
		return err
	}
	// EOF also closes the hub if the Windows parent is interrupted.
	done := make(chan struct{})
	go func() { var v any; _ = in.Decode(&v); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
