package gateway

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
)

func TestAProviderIsOnlyNamedByALoopbackAddress(t *testing.T) {
	dial := func(context.Context) (*hubclient.Conn, error) { return nil, context.Canceled }
	for _, address := range []string{"192.0.2.1:80", "bad-address", "example.com:80"} {
		o := Options{Edge: true, ID: "edge-a", Token: strings.Repeat("t", 64), Directory: t.TempDir(), Control: "127.0.0.1:0",
			Providers: map[string]http.Handler{address: http.NotFoundHandler()}}
		if err := Run(t.Context(), o, dial); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("%s: %v", address, err)
		}
	}
}
