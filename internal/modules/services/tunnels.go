package services

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// probeArgs is what services.probe asks the hub: which of its loopback ports answer.
type probeArgs struct {
	Ports []int `json:"ports"`
}

// maxProbe caps the ports one probe checks: a catalog is a handful of services.
const maxProbe = 64

// probe dials the hub's loopback on each port, all at the same time, and returns the ones that answer. It runs in the hub's own
// gitsi on any OS: the edge sends no script.
func probe(ctx context.Context, ports []int) ([]int, error) {
	if len(ports) > maxProbe {
		return nil, fmt.Errorf("at most %d ports", maxProbe)
	}
	for _, p := range ports {
		if p <= 0 || p > 65535 {
			return nil, fmt.Errorf("invalid port %d", p)
		}
	}
	up := make([]bool, len(ports))
	var wg sync.WaitGroup
	for i, p := range ports {
		wg.Go(func() {
			d := net.Dialer{Timeout: 500 * time.Millisecond}
			if c, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p))); err == nil {
				c.Close()
				up[i] = true
			}
		})
	}
	wg.Wait()
	answer := []int{}
	for i, p := range ports {
		if up[i] {
			answer = append(answer, p)
		}
	}
	return answer, nil
}

// tunnelsDir is where svc up records, while it runs, the local ports its tunnels hold: a port in use without that record is
// something else of this machine (a local database on the same port), not the tunnel. A variable in tests.
var tunnelsDir = func() string {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "gitsi", "svc")
}

// recordTunnels records ports as held by this process; release forgets them.
func recordTunnels(ports []int) (release func()) {
	dir := tunnelsDir()
	if dir == "" || os.MkdirAll(dir, 0o700) != nil {
		return func() {}
	}
	var files []string
	for _, p := range ports {
		f := filepath.Join(dir, strconv.Itoa(p))
		if fsx.WriteFileAtomic(f, []byte(strconv.Itoa(os.Getpid())), 0o600) == nil {
			files = append(files, f)
		}
	}
	return func() {
		for _, f := range files {
			_ = os.Remove(f)
		}
	}
}

// ownTunnel reports whether a running svc up holds the local port. A record whose process ended (svc up was killed) is removed.
func ownTunnel(port int) bool {
	dir := tunnelsDir()
	if dir == "" {
		return false
	}
	f := filepath.Join(dir, strconv.Itoa(port))
	b, err := os.ReadFile(f)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err == nil && processAlive(pid) {
		return true
	}
	_ = os.Remove(f)
	return false
}

// processAlive reports whether a process with that id runs. On Windows finding it opens it, which fails once it is gone.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		_ = p.Release()
		return true
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// portFree checks that 127.0.0.1:port can be listened on.
func portFree(port int) error {
	l, err := listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("local port %d cannot be used (in use, or it needs more rights): %w", port, err)
	}
	l.Close()
	return nil
}

// listen is net.Listen. A variable for tests.
var listen = net.Listen
