package devstack

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWaitReportsARowPerServiceAsItBecomesReady(t *testing.T) {
	defer func(every time.Duration) { pollEvery = every }(pollEvery)
	pollEvery = time.Millisecond
	e := fixture(t)
	var mu sync.Mutex
	var reports []string
	seen := make(chan struct{}, 1)
	e.Progress = func(message string) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, message)
		if strings.HasPrefix(message, "Waiting for 1 of 2: worker") {
			select {
			case seen <- struct{}{}:
			default:
			}
		}
	}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "ps") {
			return []byte(`{"Service":"api","State":"running","Health":"healthy"}` + "\n" + `{"Service":"worker","State":"running","Health":"starting"}`), nil
		}
		return nil, nil
	}
	done := e.watchServices(t.Context(), &startGroup{compose: "sample", items: []Planned{{Name: "api"}, {Name: "worker"}}}, time.Now())
	<-seen
	done(true)
	all := strings.Join(reports, "\n")
	for _, want := range []string{"Service api", "Service worker"} {
		if strings.Count(all, want) != 1 {
			t.Fatalf("want one %q row:\n%s", want, all)
		}
	}
}
