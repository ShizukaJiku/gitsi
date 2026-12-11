package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const baseManifest = `"version":1,"project":"p","mode":"hub","compose":{"g":{"files":["c.yml"]}},` +
	`"components":{"proxy":{"kind":"infra","group":"g","service":"proxy"},"app":{"group":"g","service":"app","uses":["mq"]}},` +
	`"environments":{"dev":%s}`

func readJSON(t *testing.T, body string) (Manifest, error) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(name, []byte(`{"x-devstack":{`+body+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return Read(t.Context(), func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}, name)
}

func manifestWith(env, extra string) string {
	return strings.Replace(baseManifest, "%s", env, 1) + extra
}

const targetJSON = `{"address_var":"MQ_ADDR","port":1414,"network":"net","protocol":"tcp","consumers":["app"]}`
const routing = `,"routing":{"proxy":"proxy","routes":%s}`

func TestDestinationExpandsToTheHandWrittenManifest(t *testing.T) {
	by := manifestWith(`{"targets":{"mq":`+targetJSON+`}}`, strings.Replace(routing, "%s", `{"mq":{"listen":19192,"local":"mq:1414"}}`, 1))
	by = strings.Replace(by, `"app":{`, `"mq":{"kind":"virtual"},"app":{`, 1)
	hand, err := readJSON(t, by)
	if err != nil {
		t.Fatal(err)
	}
	dest := manifestWith(`{}`, strings.Replace(routing, "%s", `{}`, 1)+
		`,"destinations":{"mq":{"local":"mq:1414","listen":19192,"envs":{"dev":`+targetJSON+`}}}`)
	got, err := readJSON(t, dest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, hand) {
		t.Fatalf("expanded manifest differs:\n got %#v\nwant %#v", got, hand)
	}
}

func TestDestinationErrors(t *testing.T) {
	envs := `{"targets":{"mq":` + targetJSON + `}}`
	cases := map[string]string{
		"declared twice: also in environments": manifestWith(envs, `,"destinations":{"mq":{"envs":{"dev":`+targetJSON+`}}}`),
		"unknown environment":                  manifestWith(`{}`, `,"destinations":{"mq":{"envs":{"qa":`+targetJSON+`}}}`),
		"no routing":                           manifestWith(`{}`, `,"destinations":{"mq":{"listen":1,"envs":{}}}`),
		"also in components":                   manifestWith(`{}`, `,"destinations":{"app":{"envs":{}}}`),
	}
	for want, body := range cases {
		if _, err := readJSON(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestServedBy(t *testing.T) {
	// Invalid: a non-virtual component, and a virtual one whose backing is not a runtime component.
	bad := map[string]string{
		"served_by is only for virtual": strings.Replace(manifestWith(`{}`, ``), `"app":{"group":"g","service":"app","uses":["mq"]}`,
			`"app":{"group":"g","service":"app","served_by":"proxy"}`, 1),
		"must be a runtime component": strings.Replace(manifestWith(`{}`, ``), `"app":{`,
			`"mq":{"kind":"virtual","served_by":"ghost"},"app":{`, 1),
	}
	for want, body := range bad {
		if _, err := readJSON(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	// Valid, via the destinations sugar: served_by lands on the expanded virtual component.
	body := manifestWith(`{}`, strings.Replace(routing, "%s", `{}`, 1)+
		`,"destinations":{"mq":{"local":"mq:1414","listen":19192,"served_by":"app","envs":{"dev":`+targetJSON+`}}}`)
	m, err := readJSON(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if m.Components["mq"].ServedBy != "app" {
		t.Fatalf("served_by = %q", m.Components["mq"].ServedBy)
	}
}

func TestDependencyExpandsLikeADestinationWithDerivedFacts(t *testing.T) {
	routes := strings.Replace(routing, "%s", `{}`, 1)
	routes = strings.Replace(routes, `"routes":{}`, `"routes":{},"connect_network":"net"`, 1)
	_, err := readJSON(t, manifestWith(`{}`, routes+`,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"check":{"kind":"tcp"},`+
		`"dev":{"address":"MQ_ADDR"},"uat":{"address":"MQ_ADDR","port":19999}}}`))
	if err == nil || !strings.Contains(err.Error(), "unknown environment") {
		t.Fatalf("a profile that is not an environment must be refused, got %v", err)
	}
	envs := `{}`
	dep, err := readJSON(t, manifestWith(envs, routes+`,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"check":{"kind":"tcp"},`+
		`"dev":{"address":"MQ_ADDR"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	target := dep.Environments["dev"].Targets["mq"]
	if target.AddressVar != "MQ_ADDR" || target.Network != "net" || target.Protocol != "TCP" || target.Port < 19000 || target.Port >= 20000 ||
		target.Check == nil || target.Check.Kind != "tcp" {
		t.Fatalf("%+v", target)
	}
	if dep.Routing.Routes["mq"].Listen != 19192 || dep.Components["mq"].Kind != "virtual" {
		t.Fatalf("route %+v component %+v", dep.Routing.Routes["mq"], dep.Components["mq"])
	}
	again, _ := readJSON(t, manifestWith(envs, routes+`,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"check":{"kind":"tcp"},"dev":{"address":"MQ_ADDR"}}}`))
	if again.Environments["dev"].Targets["mq"].Port != target.Port {
		t.Fatal("the derived port must be stable")
	}
}

func TestDependencyEnvBecomesAGeneratedOverrideForItsConsumersOnly(t *testing.T) {
	routes := `,"routing":{"proxy":"proxy","connect_network":"net","routes":{}}`
	body := manifestWith(`{}`, routes+`,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"tls_name_var":"MQ_TLS",`+
		`"env":{"MQ_URL":"tcp://{gateway}:{listen}/{MQ_QMGR}?sni={tls_name}"},"dev":{"address":"MQ_ADDR"}}}`)
	body = strings.Replace(body, `"app":{"group":"g","service":"app","uses":["mq"]}`, `"app":{"group":"g","service":"app","requires":["mq"]},"other":{"group":"g","service":"other"}`, 1)
	m, err := readJSON(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Environments["dev"].Required["app"], []string{"MQ_QMGR"}) {
		t.Fatalf("required = %v", m.Environments["dev"].Required)
	}
	e := Engine{Manifest: m, Env: "dev", Work: t.TempDir()}
	got := string(e.generatedOverride("g"))
	want := `"MQ_URL": "tcp://proxy:19192/${MQ_QMGR:-}?sni=${MQ_TLS:-}"`
	if !strings.Contains(got, want) || !strings.Contains(got, `"app"`) || strings.Contains(got, `"other"`) {
		t.Fatalf("%s", got)
	}
	if path := e.generatedFile("g"); path == "" || !slices.Contains(e.composeArgs("g", false), path) {
		t.Fatalf("the generated file must be passed to compose: %q", path)
	}
	if (Engine{Manifest: m, Env: "local"}).generatedOverride("g") != nil {
		t.Fatal("nothing is generated for a profile where the dependency is not remote")
	}
}
