package gateway

// The proxy registry: while an edge keeps its build proxy session open, the hub records the proxy's address in a private file
// so that hub-side builds (devstack debug, follow) started by another session can use it. The file lives as long as the session.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// edgeName is an edge's identity as the edge declares it (user@machine, like watch).
var edgeName = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// ProxyInfo describes one live build proxy on the hub.
type ProxyInfo struct {
	Edge  string    `json:"edge"`
	URL   string    `json:"url"`
	Since time.Time `json:"since"`
	Hosts []string  `json:"hosts"`
}

func proxyFile(directory, edge string) string { return filepath.Join(directory, "proxy", edge+".json") }

// registerProxy publishes info (0600: the URL carries the proxy's password) and returns the function that withdraws it.
func registerProxy(directory string, info ProxyInfo) (func(), error) {
	data, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	path := proxyFile(directory, info.Edge)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := fsx.WriteFileAtomic(path, data, 0o600); err != nil {
		return nil, err
	}
	return func() {
		// a newer session of the same edge may have replaced it: leave that one
		if cur, err := os.ReadFile(path); err == nil && string(cur) == string(data) {
			_ = os.Remove(path)
		}
	}, nil
}

// ListProxies returns the live proxies, oldest first, and deletes the records whose port no longer answers.
func ListProxies(directory string) ([]ProxyInfo, error) {
	entries, err := os.ReadDir(filepath.Join(directory, "proxy"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var live []ProxyInfo
	for _, entry := range entries {
		path := filepath.Join(directory, "proxy", entry.Name())
		var info ProxyInfo
		data, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(data, &info)
		}
		if err == nil && edgeName.MatchString(info.Edge) && proxyAnswers(info.URL) {
			live = append(live, info)
			continue
		}
		_ = os.Remove(path)
	}
	slices.SortFunc(live, func(a, b ProxyInfo) int { return a.Since.Compare(b.Since) })
	return live, nil
}

func proxyAnswers(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return false
	}
	conn, err := net.DialTimeout("tcp", u.Host, time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// ResolveProxy picks the proxy a hub-side build uses: the one of edge via, else the only live one, else none (empty URL).
// Several live proxies without via is an error that lists them.
func ResolveProxy(directory, via string) (string, error) {
	live, err := ListProxies(directory)
	if err != nil {
		return "", err
	}
	if via != "" {
		for _, info := range live {
			if info.Edge == via {
				return info.URL, nil
			}
		}
		return "", fmt.Errorf("edge %s has no build proxy open: start gitsi devstack proxy on it (the VPN edge)", via)
	}
	switch len(live) {
	case 0:
		return "", nil
	case 1:
		return live[0].URL, nil
	}
	names := make([]string, len(live))
	for i, info := range live {
		names[i] = info.Edge
	}
	return "", fmt.Errorf("several edges offer a build proxy (%s): choose one with --via", strings.Join(names, ", "))
}
