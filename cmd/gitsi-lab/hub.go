package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var systems = []string{"linux", "windows", "darwin"}

type peer struct{ OS, IP, User, Client, Host string }

var publicKey = regexp.MustCompile("^ssh-ed25519 [A-Za-z0-9+/]{68}$")
var account = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$")

func (p peer) valid(platform string) bool {
	ip, err := netip.ParseAddr(p.IP)
	return err == nil && netip.MustParsePrefix("100.64.0.0/10").Contains(ip) && p.OS == platform && account.MatchString(p.User) && publicKey.MatchString(p.Client) && publicKey.MatchString(p.Host)
}

func prepare(ctx context.Context, root, ip string) (peer, error) {
	u, err := user.Current()
	if err != nil {
		return peer{}, err
	}
	p := peer{OS: runtime.GOOS, User: filepath.Base(u.Username), IP: ip}
	if !account.MatchString(p.User) {
		return p, errors.New("unsupported SSH username")
	}
	for name, target := range map[string]*string{"client": &p.Client, "host": &p.Host} {
		path := filepath.Join(root, name)
		if b, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "lab", "-f", path).CombinedOutput(); err != nil {
			return p, fmt.Errorf("ssh-keygen: %w %s", err, b)
		}
		b, err := os.ReadFile(path + ".pub")
		if err != nil {
			return p, err
		}
		*target = strings.TrimSuffix(strings.TrimSpace(string(b)), " lab")
		if !publicKey.MatchString(*target) {
			return p, errors.New("invalid ed25519 key")
		}
	}
	return p, nil
}

func portFor(osName string) int {
	for i, v := range systems {
		if v == osName {
			return 22440 + i
		}
	}
	return 0
}

// Each edge gets a separate hub home and listener accepting only that edge's key.
func startHub(ctx context.Context, root, binary, server string, local, edge peer, port int) (func(), error) {
	home := filepath.Join(root, "hub-"+edge.OS)
	app := filepath.Join(home, ".gitsi")
	if err := os.MkdirAll(app, 0700); err != nil {
		return nil, err
	}
	if err := copyFile(binary, filepath.Join(app, exe("gitsi"))); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(app, "config.json"), []byte(`{"version":1,"role":"hub","policy":{"allow_send":true,"allow_take":true,"allow_exec":true,"allow_services":true,"audit":true}}`), 0600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(home, "authorized_keys"), []byte(edge.Client+"\n"), 0600); err != nil {
		return nil, err
	}
	host := local.IP
	if local.OS == edge.OS {
		host = "127.0.0.1"
	}
	h := filepath.ToSlash(home)
	if strings.ContainsAny(h, "\r\n\"%") {
		return nil, errors.New("unsupported temporary directory")
	}
	config := fmt.Sprintf(`ListenAddress %s
Port %d
HostKey "%s/host"
PidFile none
AllowUsers %s
AuthorizedKeysFile "%s/authorized_keys"
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
AllowAgentForwarding no
AllowTcpForwarding local
PermitOpen 127.0.0.1:*
PermitTTY no
Subsystem sftp internal-sftp
SetEnv "HOME=%s" "USERPROFILE=%s" "GITSI_LAB_DONE=%s/done"
`, host, port, filepath.ToSlash(root), local.User, h, h, h, h)
	if runtime.GOOS == "windows" {
		config += "StrictModes no\n"
	}
	conf := filepath.Join(home, "sshd_config")
	if err := os.WriteFile(conf, []byte(config), 0600); err != nil {
		return nil, err
	}
	c := exec.CommandContext(ctx, server, "-D", "-e", "-f", conf)
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		return nil, err
	}
	stop := func() { _ = c.Process.Kill(); _ = c.Wait() }
	wait, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if err := ready(wait, net.JoinHostPort(host, strconv.Itoa(port))); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

func exercise(ctx context.Context, root, binary, server, report string, peers []peer) error {
	var local peer
	for _, p := range peers {
		if p.OS == runtime.GOOS {
			local = p
		}
	}
	port := portFor(local.OS)
	if len(peers) == 1 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		port = l.Addr().(*net.TCPAddr).Port
		l.Close()
	}
	for _, edge := range peers {
		listen := portFor(edge.OS)
		if len(peers) == 1 {
			listen = port
		}
		stop, err := startHub(ctx, root, binary, server, local, edge, listen)
		if err != nil {
			return err
		}
		defer stop()
	}
	return runEdges(ctx, root, binary, report, local, port, peers)
}

func runEdges(ctx context.Context, root, binary, report string, local peer, port int, peers []peer) error {
	results := []result{}
	var failures []error
	for _, hub := range peers {
		if hub.OS == local.OS {
			hub.IP = "127.0.0.1"
		}
		wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
		err := ready(wait, net.JoinHostPort(hub.IP, strconv.Itoa(port)))
		cancel()
		if err != nil {
			r := result{Edge: local.OS, Hub: hub.OS}
			r.summarize()
			results = append(results, r)
			if err := writeReport(report, results); err != nil {
				return err
			}
			failures = append(failures, err)
			continue
		}
		s, err := newSuite(ctx, root, binary, hub, port)
		if err != nil {
			return err
		}
		r := s.test()
		results = append(results, r)
		if !r.ok() {
			failures = append(failures, fmt.Errorf("%s -> %s failed", local.OS, hub.OS))
		}
		if err := writeReport(report, results); err != nil {
			return err
		}
		if len(peers) > 1 && hub.OS != local.OS {
			_, err = s.command(0, "run", s.shell("touch \"$GITSI_LAB_DONE\"", "New-Item -Type File -Path $env:GITSI_LAB_DONE"))
			if err != nil {
				failures = append(failures, err)
			}
		}
	}
	// Keep the servers alive until every other runner has finished its edge tests.
	if err := waitForEdges(ctx, root, local, peers); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func waitForEdges(ctx context.Context, root string, local peer, peers []peer) error {
	for _, edge := range peers {
		if edge.OS == local.OS {
			continue
		}
		for {
			if _, err := os.Stat(filepath.Join(root, "hub-"+edge.OS, "done")); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("waiting for %s: %w", edge.OS, ctx.Err())
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}
