package devstack

import (
	"strings"
	"testing"
)

func minimalManifest() Manifest {
	return Manifest{
		Version: 1, Project: "shop", Mode: "local",
		Compose:      map[string]Group{"app": {Files: []string{"compose.yml"}}},
		Components:   map[string]Component{"api": {Group: "app", Service: "api"}},
		Environments: map[string]Environment{"dev": {}},
	}
}

func TestManifestValidationRejectsInvalidRuntimeAndSelectionContracts(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Manifest)
		want string
	}{
		{"missing version", func(m *Manifest) { m.Version = 0 }, "version 1"},
		{"invalid project", func(m *Manifest) { m.Project = "two words" }, "project name"},
		{"invalid mode", func(m *Manifest) { m.Mode = "other" }, "mode"},
		{"empty components", func(m *Manifest) { m.Components = nil }, "components and environments"},
		{"empty environments", func(m *Manifest) { m.Environments = nil }, "components and environments"},
		{"invalid Compose group", func(m *Manifest) { m.Compose["bad group"] = m.Compose["app"]; delete(m.Compose, "app") }, "Compose group"},
		{"invalid Compose project", func(m *Manifest) { g := m.Compose["app"]; g.Name = "bad name"; m.Compose["app"] = g }, "Compose group"},
		{"invalid repository", func(m *Manifest) { m.Repositories = map[string]Repository{"source": {Branch: "-main"}} }, "repository"},
		{"invalid component name", func(m *Manifest) { m.Components = map[string]Component{"bad name": {Group: "app", Service: "api"}} }, "component"},
		{"unknown component kind", func(m *Manifest) { c := m.Components["api"]; c.Kind = "other"; m.Components["api"] = c }, "unknown kind"},
		{"virtual runtime service", func(m *Manifest) { c := m.Components["api"]; c.Kind = "virtual"; m.Components["api"] = c }, "virtual components"},
		{"runtime without compose group", func(m *Manifest) { c := m.Components["api"]; c.Group = "missing"; m.Components["api"] = c }, "Compose group and service"},
		{"duplicate Compose service", func(m *Manifest) { m.Components["worker"] = Component{Group: "app", Service: "api"} }, "both declare Compose service"},
		{"nonvirtual backing", func(m *Manifest) { c := m.Components["api"]; c.ServedBy = "api"; m.Components["api"] = c }, "served_by is only"},
		{"virtual self backing", func(m *Manifest) { m.Components["logic"] = Component{Kind: "virtual", ServedBy: "logic"} }, "cannot name itself"},
		{"missing backing component", func(m *Manifest) { m.Components["logic"] = Component{Kind: "virtual", ServedBy: "missing"} }, "must be a runtime component"},
		{"repository without build", func(m *Manifest) {
			m.Repositories = map[string]Repository{"source": {Branch: "main"}}
			c := m.Components["api"]
			c.Repo = "source"
			m.Components["api"] = c
		}, "requires a build command"},
		{"debug without repository", func(m *Manifest) { c := m.Components["api"]; c.Debug = "jvm"; m.Components["api"] = c }, "JVM debug requires"},
		{"build without image", func(m *Manifest) {
			c := m.Components["api"]
			c.Build, c.Image = &Build{Command: []string{"make"}}, ""
			m.Components["api"] = c
		}, "build needs an image"},
		{"build without a recipe", func(m *Manifest) {
			c := m.Components["api"]
			c.Build, c.Image = &Build{}, "api:latest"
			m.Components["api"] = c
		}, "build needs an image"},
		{"unknown dependency", func(m *Manifest) { c := m.Components["api"]; c.Requires = []string{"missing"}; m.Components["api"] = c }, "unknown dependency"},
		{"invalid required variable", func(m *Manifest) { c := m.Components["api"]; c.Required = []string{"bad key"}; m.Components["api"] = c }, "invalid required variable"},
		{"empty selection", func(m *Manifest) { m.Selections = map[string][]string{"default": nil} }, "invalid selection"},
		{"selection named like a component", func(m *Manifest) { m.Selections = map[string][]string{"api": {"api"}} }, `selection "api" has the name of a component`},
		{"unknown selection member", func(m *Manifest) { m.Selections = map[string][]string{"default": {"missing"}} }, "unknown component"},
		{"short conflict", func(m *Manifest) { m.Conflicts = [][]string{{"api"}} }, "conflict needs two or more"},
		{"unknown mandatory component", func(m *Manifest) { m.Always = []string{"missing"} }, "unknown component"},
		{"invalid environment name", func(m *Manifest) { m.Environments = map[string]Environment{"bad name": {}} }, "invalid environment"},
		{"absolute private file", func(m *Manifest) { m.Environments["dev"] = Environment{Private: "/outside.json"} }, "private file"},
		{"unknown override group", func(m *Manifest) {
			m.Environments["dev"] = Environment{Overrides: map[string][]string{"missing": {"dev.yml"}}}
		}, "unknown Compose group"},
		{"remote target in local mode", func(m *Manifest) {
			m.Environments["dev"] = Environment{Targets: map[string]Target{"api": {AddressVar: "API", Port: 80, Network: "app", Protocol: "tcp"}}}
		}, "invalid remote target"},
		{"required keys for unknown component", func(m *Manifest) {
			m.Environments["dev"] = Environment{Required: map[string][]string{"missing": {"API"}}}
		}, "unknown component"},
		{"routing without infra proxy", func(m *Manifest) { m.Routing = &Routing{Proxy: "api"} }, "infrastructure proxy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := minimalManifest()
			tc.edit(&m)
			if err := m.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation returned %v, want %q", err, tc.want)
			}
		})
	}
}

func TestManifestValidationChecksRoutingAndGatewayContracts(t *testing.T) {
	cases := []struct {
		name    string
		routing Routing
		want    string
	}{
		{name: "invalid gateway hostname", routing: Routing{Address: "not a hostname"}, want: "invalid routing gateway hostname"},
		{name: "gateway compose replaces step", routing: Routing{Gateway: "gateway", GatewayStep: &Step{}, GatewayCompose: &GatewayCompose{}}, want: "replaces gateway_step"},
		{name: "gateway compose needs name", routing: Routing{GatewayCompose: &GatewayCompose{}}, want: "named gateway"},
		{name: "gateway compose needs private network", routing: Routing{Gateway: "gateway", GatewayCompose: &GatewayCompose{
			File: "gateway.yml", Project: "gateway", Service: "proxy", Image: "proxy:latest", ImageVar: "PROXY_IMAGE", Network: DockerNetwork{Name: "proxy"},
		}}, want: "private Docker network"},
		{name: "invalid connect network", routing: Routing{ConnectNetwork: "bad network"}, want: "connect_network must name"},
		{name: "connect network replaces step", routing: Routing{ConnectNetwork: "private", Connect: &Step{}}, want: "connect_network must name"},
		{name: "unknown route component", routing: Routing{Routes: map[string]Route{"api": {Remote: "missing", Listen: 8000}}}, want: "invalid stream route"},
		{name: "invalid local endpoint", routing: Routing{Routes: map[string]Route{"api": {Remote: "api", Local: "invalid", Listen: 8000}}}, want: "invalid stream route"},
		{name: "invalid tls name variable", routing: Routing{Routes: map[string]Route{"api": {Remote: "api", TLSNameVar: "bad key", Listen: 8000}}}, want: "invalid stream route"},
		{name: "invalid listen port", routing: Routing{Routes: map[string]Route{"api": {Remote: "api", Listen: 65536}}}, want: "invalid stream route"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := minimalManifest()
			m.Components["proxy"] = Component{Kind: "infra", Group: "app", Service: "proxy"}
			tc.routing.Proxy = "proxy"
			m.Routing = &tc.routing
			if err := m.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation returned %v, want %q", err, tc.want)
			}
		})
	}
	valid := minimalManifest()
	valid.Components["proxy"] = Component{Kind: "infra", Group: "app", Service: "proxy"}
	valid.Routing = &Routing{Proxy: "proxy", Routes: map[string]Route{"api": {Remote: "api", Local: "127.0.0.1:8080", Listen: 8443}}}
	if err := valid.validate(); err != nil {
		t.Fatalf("valid local route rejected: %v", err)
	}
}
