package devstack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestABlockingFindingKeepsTheReasonOfCompose(t *testing.T) {
	f := blocking("hub", errors.New("api: invalid effective Compose configuration of a.yml (sources: x, y): service \"api\" refers to undefined network shop"))
	if f.Subject != "api" || f.Message != `invalid effective Compose configuration of a.yml: service "api" refers to undefined network shop` {
		t.Errorf("%+v", f)
	}
}

func TestMissingCertificatesWarnsOnlyForABindMountedMissingFile(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "there.jks")
	if err := os.WriteFile(present, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ := json.Marshal(filepath.ToSlash(dir))
	model := func(opts, target string) []byte {
		return []byte(`{"services":{"app":{"environment":{"JAVA_TOOL_OPTIONS":` + jsonString(opts) +
			`},"volumes":[{"type":"bind","source":` + string(src) + `,"target":"` + target + `"}]}}}`)
	}
	missing := func(model []byte, service string) string {
		return strings.TrimPrefix(strings.Join(missingCertificates(model, service), "; "), "JAVA_TOOL_OPTIONS points to a certificate file that is not on the hub: ")
	}
	// Mounted dir, file missing inside it: warn with the host path.
	if got := missing(model("-Djavax.net.ssl.trustStore=/trust/missing.jks", "/trust"), "app"); got != filepath.Join(dir, "missing.jks") {
		t.Errorf("missing file in a bind mount: got %q", got)
	}
	// The usual name in the JDK has no extension.
	if got := missing(model("-Djavax.net.ssl.trustStore=/trust/cacerts", "/trust"), "app"); got != filepath.Join(dir, "cacerts") {
		t.Errorf("a store without extension: got %q", got)
	}
	// The file is there: no warning.
	if got := missing(model("-Djavax.net.ssl.trustStore=/trust/there.jks", "/trust"), "app"); got != "" {
		t.Errorf("present truststore must not warn: %q", got)
	}
	// Truststore path is not under any bind mount (baked into the image): not ours to check.
	if got := missing(model("-Djavax.net.ssl.trustStore=/opt/java/cacerts", "/trust"), "app"); got != "" {
		t.Errorf("path outside a bind mount must not warn: %q", got)
	}
	// Any technology: what counts is that a variable names a certificate file.
	node := []byte(`{"services":{"app":{"environment":{"NODE_EXTRA_CA_CERTS":"/trust/corp.pem","LOG":"/trust/app.log"},"volumes":[{"type":"bind","source":` + string(src) + `,"target":"/trust"}]}}}`)
	if got := missingCertificates(node, "app"); len(got) != 1 || !strings.HasPrefix(got[0], "NODE_EXTRA_CA_CERTS ") {
		t.Errorf("%q", got)
	}
	// No JAVA_TOOL_OPTIONS at all.
	if got := missing([]byte(`{"services":{"app":{}}}`), "app"); got != "" {
		t.Errorf("no options, no warning: %q", got)
	}
}

func TestUnbackedRoute(t *testing.T) {
	e := Engine{Manifest: Manifest{
		Components: map[string]Component{"redis": {Group: "g", Service: "redis"}},
		Routing: &Routing{Routes: map[string]Route{
			"broker":  {Local: "127.0.0.1:18081"}, // a route to a loopback nothing serves
			"session": {Local: "redis:6380"},      // a route to a running service
			"azure":   {Local: "127.0.0.1:1"},     // a loopback, but modeled as a dependency (target in dev)
		}},
		Environments: map[string]Environment{"dev": {Targets: map[string]Target{"azure": {}}}},
	}}
	p := Plan{Components: []Planned{{Name: "redis", Compose: "g/redis"}}}
	if !e.unbackedRoute(p, "broker") {
		t.Fatal("a route to a loopback with no backing modeled must be flagged")
	}
	if e.unbackedRoute(p, "session") {
		t.Fatal("a route whose local endpoint is a running service is backed")
	}
	if e.unbackedRoute(p, "azure") {
		t.Fatal("a destination that is a target in some profile is a modeled dependency")
	}
	if e.unbackedRoute(p, "nameless") {
		t.Fatal("a component with no route is not an unbacked route")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDoctorSplitsJoinedErrorsAndNamesTheKey(t *testing.T) {
	err := errors.Join(fmt.Errorf("api: required variable PW is missing (sources: a)"), errors.Join(errors.New("Docker engine is unavailable"), errors.New("x")))
	parts := flatten(err)
	if len(parts) != 3 {
		t.Fatalf("flatten = %v", parts)
	}
	if f := blocking("hub", parts[0]); f.Key != "PW" || f.Level != "blocking" || f.Side != "hub" {
		t.Fatalf("finding = %+v", f)
	}
	if f := blocking("hub", errors.New("soap-core: SHOP_DEV_SOAP_TLS_NAME must contain a TLS hostname")); f.Key != "SHOP_DEV_SOAP_TLS_NAME" {
		t.Fatalf("fallback key = %+v", f)
	}
	if f := blocking("hub", errors.New("docker: COMPOSE_PROJECT_NAME is set twice")); f.Key != "" {
		t.Fatalf("a variable Docker mentions is not a key to set: %+v", f)
	}
	if f := blocking("hub", parts[1]); f.Key != "" {
		t.Fatalf("no key expected: %+v", f)
	}
	if Blocks([]Finding{{Level: "warning"}}) || !Blocks([]Finding{{Level: "warning"}, {Level: "blocking"}}) {
		t.Fatal("only blocking findings block")
	}
}

func TestMissingBindSourcesReportsOnlyAbsentAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	absent := filepath.Join(dir, "redis-ca.pem")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	model := fmt.Sprintf(`{"services":{"s":{"volumes":[{"type":"bind","source":%q},{"type":"bind","source":%q},{"type":"bind","source":%q},{"type":"volume","source":"data"},{"type":"bind","source":"relative"}]}}}`,
		filepath.ToSlash(present), filepath.ToSlash(absent), filepath.ToSlash(absent))
	if got := missingBindSources([]byte(model), "s"); !slices.Equal(got, []string{filepath.ToSlash(absent)}) {
		t.Fatalf("missing = %v", got)
	}
	if got := missingBindSources([]byte("not json"), "s"); got != nil {
		t.Fatalf("a model it cannot read reports nothing: %v", got)
	}
}

func TestFindingKeyComesFromTheErrorNotItsText(t *testing.T) {
	// the text names a different upper-case word on purpose: only the structured key may count
	err := componentFailure("api", keyError("REAL_KEY", "required variable REAL_KEY is missing, not SOME_OTHER must be set (sources: a)"))
	if f := blocking("hub", err); f.Key != "REAL_KEY" || f.Subject != "api" {
		t.Fatalf("%+v", f)
	}
	if f := blocking("hub", errors.New("api: variable FOREIGN is not set")); f.Key != "FOREIGN" {
		t.Fatalf("a foreign error still falls back to its text: %+v", f)
	}
}
