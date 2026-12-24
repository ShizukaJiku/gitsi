package devstack

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestDiagnoseHubReportsUnbackedRouteAndMissingHostFiles(t *testing.T) {
	e := fixture(t)
	e.Manifest.Routing = &Routing{
		Address: "127.0.0.1",
		Routes:  map[string]Route{"orphan": {Local: "127.0.0.1:19000", Listen: 19000}},
	}
	e.Manifest.Components["orphan"] = Component{Kind: "virtual"}
	missing := t.TempDir() + "/does-not-exist/redis.jks"
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "config") && slices.Contains(args, "--format") {
			return []byte(fmt.Sprintf(`{"services":{"api":{"image":"fixture/api","environment":{"JAVA_TOOL_OPTIONS":"-Djavax.net.ssl.trustStore=/trust/redis.jks"},"volumes":[{"type":"bind","source":%q,"target":"/trust"}]},"db":{"image":"fixture/db"},"unrelated":{"image":"fixture/no"},"worker":{"image":"fixture/worker"}}}`, missing)), nil
		}
		return nil, nil
	}

	findings := e.DiagnoseHub(t.Context(), []string{"api", "orphan"})
	var routeWarned, bindWarned, trustWarned bool
	for _, finding := range findings {
		if finding.Level != "warning" || finding.Side != "hub" {
			continue
		}
		if finding.Subject == "orphan" && strings.Contains(finding.Message, "nothing in the stack serves") {
			routeWarned = true
		}
		if finding.Subject == "api" && strings.Contains(finding.Message, "bind mount source") {
			bindWarned = true
		}
		if finding.Subject == "api" && strings.Contains(finding.Message, "certificate file that is not on the hub") {
			trustWarned = true
		}
	}
	if !routeWarned || !bindWarned || !trustWarned {
		t.Fatalf("missing diagnostics: route=%v bind=%v truststore=%v; findings=%+v", routeWarned, bindWarned, trustWarned, findings)
	}
}
