package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// The debugger port is announced only when the deployed service's own container publishes it on hub loopback.
func TestStartChecksTheDebugPortBelongsToTheService(t *testing.T) {
	for _, tc := range []struct {
		name, published string
		fails           error
		want            string
	}{
		{name: "published by the service", published: "127.0.0.1:40123\n"},
		{name: "another port", published: "127.0.0.1:40999\n", want: `on "127.0.0.1:40999"`},
		{name: "not on loopback", published: "0.0.0.0:40123\n[::]:40123\n", want: `on "0.0.0.0:40123 [::]:40123"`},
		{name: "nothing published", fails: errors.New("no port 5005/tcp for container"), want: "on nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			var asked []string
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if i := slices.Index(args, "port"); i >= 0 {
					asked = args[i+1:]
					return []byte(tc.published), tc.fails
				}
				return nil, nil
			}
			s := State{Pending: &Plan{Services: map[string]ServiceVersion{"api": {DebugPort: 40123, Hold: true}}}}
			err := e.start(t.Context(), Planned{Name: "api", Kind: "service", Compose: "sample"}, &s, false, "effective-x")
			if !slices.Equal(asked, []string{"api", "5005"}) {
				t.Fatalf("the port must be read from the deployed service's mapping, asked %q", asked)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("a port the service does not publish must not be announced")
			}
			for _, part := range []string{"api:", "127.0.0.1:40123", "service api", "port 5005", tc.want} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error %q lacks %q", err, part)
				}
			}
		})
	}
}
