package gateway

// The proxy registry: while an edge keeps its build proxy session open, the hub records the proxy's address in a private file
// so that hub-side builds (devstack debug, follow) started by another session can use it. The file lives as long as the session.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/ident"
)

// ProxyInfo describes one live build proxy on the hub.
type ProxyInfo struct {
	Edge  string    `json:"edge"`
	URL   string    `json:"url"`
	Since time.Time `json:"since"`
	Hosts []string  `json:"hosts"`
}

func proxyFile(directory, edge string) string { return filepath.Join(directory, "proxy", edge+".json") }

// registerProxy publishes info (0600: the URL carries the proxy's password) and returns the function that withdraws it,
// which reports whether that edge is left without a proxy (false: a newer session of it has one).
func registerProxy(directory string, info ProxyInfo) (withdraw func() bool, err error) {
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
	return func() bool {
		cur, err := fsx.ReadFileRetry(path)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		// a newer session of the same edge may have replaced it, or be doing it now: leave that one
		if err != nil || string(cur) != string(data) {
			return false
		}
		_ = os.Remove(path)
		return true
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
		if filepath.Ext(entry.Name()) != ".json" { // one being written
			continue
		}
		path := filepath.Join(directory, "proxy", entry.Name())
		var info ProxyInfo
		data, err := fsx.ReadFileRetry(path)
		if err != nil {
			continue
		}
		answers, gone := false, true
		if json.Unmarshal(data, &info) == nil && ident.Named(info.Edge) {
			answers, gone = proxyAnswers(info.URL)
		}
		if answers {
			live = append(live, info)
		} else if gone {
			_ = os.Remove(path)
		}
	}
	slices.SortFunc(live, func(a, b ProxyInfo) int { return a.Since.Compare(b.Since) })
	return live, nil
}

// proxyAnswers reports whether the proxy of a record is there, and otherwise whether it is gone for good: nothing listens on its port, or
// another program does (a session that was killed leaves its record).
func proxyAnswers(raw string) (answers, gone bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return false, true
	}
	conn, err := net.DialTimeout("tcp", u.Host, time.Second)
	if err != nil {
		var timeout net.Error
		return false, !errors.As(err, &timeout) || !timeout.Timeout()
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	// without the password: only the proxy asks for one like this
	if _, err := io.WriteString(conn, "GET http://gitsi.invalid/ HTTP/1.1\r\nHost: gitsi.invalid\r\nConnection: close\r\n\r\n"); err != nil {
		return false, false
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return false, false
	}
	resp.Body.Close()
	ours := resp.StatusCode == http.StatusProxyAuthRequired && resp.Header.Get("Proxy-Authenticate") == proxyRealm
	return ours, !ours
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
