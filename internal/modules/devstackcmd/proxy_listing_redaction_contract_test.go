package devstackcmd

import (
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestProxyListingRedactsCredentialURLInJSONAndShowsSafeSummary(t *testing.T) {
	previous := listBuildProxies
	listBuildProxies = func(string) ([]gateway.ProxyInfo, error) {
		return []gateway.ProxyInfo{{
			Edge: "dev@laptop", URL: "http://gitsi:SECRET@127.0.0.1:4567", Since: time.Unix(1, 0), Hosts: []string{"repo.example:443"},
		}}, nil
	}
	t.Cleanup(func() { listBuildProxies = previous })
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())

	var output strings.Builder
	env := &module.Env{Stdout: &output, Stderr: &output, JSON: true}
	if err := proxies(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, `"edge": "dev@laptop"`) || !strings.Contains(got, `"url": ""`) || strings.Contains(got, "SECRET") {
		t.Fatalf("proxy JSON leaks credentials or omits entry: %s", got)
	}

	output.Reset()
	env.JSON = false
	if err := proxies(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, "dev@laptop") || !strings.Contains(got, "1 destinations") || strings.Contains(got, "SECRET") {
		t.Fatalf("proxy summary = %q", got)
	}
}
