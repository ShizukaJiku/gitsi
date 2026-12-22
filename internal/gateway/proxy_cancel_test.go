package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// Downloads through the edge cancelled half way, several at once, leave nothing open: every connection is recorded as closed
// on both machines, the proxy keeps serving, and ending the session returns at once.
func TestBuildProxyCleansUpAfterCancelledConcurrentDownloads(t *testing.T) {
	endless := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/small" {
			io.WriteString(w, "small")
			return
		}
		chunk := strings.Repeat("x", 1024)
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer endless.Close()
	host := endless.Listener.Addr().String()

	edgeDir, hubDir := t.TempDir(), t.TempDir()
	s := state{History: map[uint64]configuration{}, Trusted: map[string]string{}}.publish(configuration{Targets: map[string]target{
		"repo": {Address: host, Consumer: buildConsumer},
	}})
	if err := s.save(filepath.Join(edgeDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	edge, hubSide := net.Pipe()
	served := make(chan error, 1)
	go func() {
		first, err := proto.ReadFrame(hubSide)
		if err != nil {
			served <- err
			return
		}
		served <- ServeBuildProxy(context.Background(), first, hubSide, hubSide, hubDir, nil)
	}()
	address, stop, err := OfferBuildHosts(context.Background(), edge, func() { edge.Close(); hubSide.Close() }, edgeDir, "", []string{host}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	proxy, _ := url.Parse(address)
	client := func() *http.Client {
		tr := endless.Client().Transport.(*http.Transport).Clone()
		tr.Proxy, tr.DisableKeepAlives = http.ProxyURL(proxy), true
		return &http.Client{Transport: tr}
	}

	const downloads = 6
	ctx, cancel := context.WithCancel(context.Background())
	var started, done sync.WaitGroup
	started.Add(downloads)
	for range downloads {
		done.Go(func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endless.URL+"/big", nil)
			res, err := client().Do(req)
			if err != nil {
				started.Done()
				t.Errorf("download did not start: %v", err)
				return
			}
			defer res.Body.Close()
			buf := make([]byte, 1024)
			_, err = io.ReadFull(res.Body, buf)
			started.Done()
			if err != nil {
				return
			}
			io.Copy(io.Discard, res.Body) // until the cancellation cuts it
		})
	}
	started.Wait()
	cancel()
	done.Wait()

	// every connection the cancelled downloads opened ends, on the edge and on the hub
	balanced := func(dir string) (bool, string) {
		raw, _ := os.ReadFile(filepath.Join(dir, "connections.log"))
		opened, closed := strings.Count(string(raw), `"event":"opened"`), strings.Count(string(raw), `"event":"closed"`)
		return opened >= downloads && opened == closed, string(raw)
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, dir := range []string{edgeDir, hubDir} {
		for {
			ok, raw := balanced(dir)
			if ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("connections left open in %s:\n%s", dir, raw)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// the proxy still serves after them
	res, err := client().Get(endless.URL + "/small")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "small" {
		t.Fatalf("%q", body)
	}

	ended := make(chan struct{})
	go func() { stop(); <-served; close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("ending the session must not wait for the cancelled downloads")
	}
}
