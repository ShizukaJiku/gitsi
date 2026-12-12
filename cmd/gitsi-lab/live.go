package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Keep the CLI and its SSH children in the same disposable process group.
func (s *suite) live(args []string, probe func(context.Context, string) error) error {
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	log := filepath.Join(s.home, args[0]+".log")
	f, err := os.Create(log)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(s.binary, args...)
	cmd.Dir = s.home
	cmd.Env = s.env
	cmd.Stdout = f
	cmd.Stderr = f
	if err = startTree(cmd); err != nil {
		return err
	}
	defer func() { stopTree(cmd); _ = cmd.Wait() }()
	return probe(ctx, log)
}
func waitOutput(ctx context.Context, path, want string) error {
	for {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), want) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %.500s", want, b)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *suite) tunnel() error {
	// Forward the hub's own loopback test listener, never a machine's regular SSH port.
	remote := portFor(s.hub.OS)
	if s.hub.OS == runtime.GOOS {
		remote = s.port
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	a := l.Addr().(*net.TCPAddr)
	l.Close()
	if _, err := s.command(0, "svc", "add", "lab", strconv.Itoa(remote), "-local", strconv.Itoa(a.Port)); err != nil {
		return err
	}
	return s.live([]string{"svc", "up", "lab"}, func(ctx context.Context, log string) error {
		if err := waitOutput(ctx, log, "Tunnels open"); err != nil {
			return err
		}
		if err := ready(ctx, a.String()); err != nil {
			return err
		}
		conn, err := net.DialTimeout("tcp", a.String(), 3*time.Second)
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		return contains(line, err, "SSH-2.0-")
	})
}
