package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One invalid value per condition: an invalid manifest must not load.
func TestManifestValidationRefusals(t *testing.T) {
	remote := func(m *Manifest, edit func(*Target)) {
		target := Target{AddressVar: "API_ADDRESS", Port: 8000, Network: "app", Protocol: "tcp"}
		edit(&target)
		m.Mode = "hub"
		m.Environments["dev"] = Environment{Targets: map[string]Target{"api": target}}
	}
	repo := func(m *Manifest, name string, r Repository) { m.Repositories = map[string]Repository{name: r} }
	build := func(m *Manifest, b Build) {
		c := m.Components["api"]
		c.Build, c.Image = &b, "api:latest"
		if b.Maven != nil || b.Docker != nil {
			c.Repo = "src"
			repo(m, "src", Repository{Branch: "main"})
		}
		m.Components["api"] = c
	}
	cases := map[string]struct {
		edit func(*Manifest)
		want string
	}{
		"repository name":  {func(m *Manifest) { repo(m, "a b", Repository{Branch: "main"}) }, "invalid repository"},
		"no branch":        {func(m *Manifest) { repo(m, "src", Repository{}) }, "invalid repository"},
		"option as branch": {func(m *Manifest) { repo(m, "src", Repository{Branch: "-x"}) }, "invalid repository"},
		"no origin on hub": {func(m *Manifest) { m.Mode = "hub"; repo(m, "src", Repository{Branch: "main"}) }, "invalid repository"},
		"path outside":     {func(m *Manifest) { repo(m, "src", Repository{Branch: "main", Path: "../x"}) }, "invalid repository"},
		"starts_after": {func(m *Manifest) {
			c := m.Components["api"]
			c.StartsAfter = []string{"api"}
			m.Components["api"] = c
		}, "must also be in requires"},
		"build variable":    {func(m *Manifest) { build(m, Build{Command: []string{"make"}, Env: []string{"a b"}}) }, "invalid build environment variable"},
		"Maven file":        {func(m *Manifest) { build(m, Build{Maven: &MavenImage{Java: "21"}}) }, "invalid project path"},
		"Maven Java":        {func(m *Manifest) { build(m, Build{Maven: &MavenImage{Dockerfile: "Dockerfile"}}) }, "Maven build needs"},
		"Docker file":       {func(m *Manifest) { build(m, Build{Docker: &DockerImage{}}) }, "invalid project path"},
		"network command":   {func(m *Manifest) { m.Setup = []Step{{Network: &DockerNetwork{Name: "app"}, Command: []string{"true"}}} }, "network setup cannot include a command"},
		"required variable": {func(m *Manifest) { m.Environments["dev"] = Environment{Required: map[string][]string{"api": {"a b"}}} }, "invalid required variable"},
		"provider":          {func(m *Manifest) { remote(m, func(target *Target) { target.Provider = "a b" }) }, "invalid provider"},
	}
	for name, c := range cases {
		m := minimalManifest()
		c.edit(&m)
		if err := m.validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

func TestDependencyAndCheckRefusals(t *testing.T) {
	expand := func(name string, dep Dependency) error {
		m := minimalManifest()
		m.Mode = "hub"
		c := m.Components["api"]
		c.Requires = []string{name}
		m.Components["api"] = c
		m.Routing = &Routing{Proxy: "api", ConnectNetwork: "app"}
		m.Dependencies = map[string]Dependency{name: dep}
		return m.expandDependencies()
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"name":           {expand("a b", Dependency{}), "invalid dependency"},
		"env_for":        {expand("db", Dependency{EnvFor: map[string]map[string]string{"other": {"A": "b"}}}), "unknown component"},
		"variable name":  {expand("db", Dependency{Env: map[string]string{"a b": "c"}}), "invalid variable name"},
		"mail check":     {TargetCheck{Kind: "mail"}.validate(), "only a mail check"},
		"not mail":       {TargetCheck{Kind: "tcp", TransportVar: "T"}.validate(), "only a mail check"},
		"check variable": {TargetCheck{Kind: "http", PathVar: "a b"}.validate(), "invalid protocol check variable"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, c.err, c.want)
		}
	}
	e := Engine{EdgeValues: map[string]string{"API_ADDRESS": "192.0.2.1:443"}}
	_, err := e.targetOptions(Target{AddressVar: "API_ADDRESS", Check: &TargetCheck{Kind: "https"}})
	if err == nil || !strings.Contains(err.Error(), "requires tls_name_var") {
		t.Errorf("TLS against an IP: %v", err)
	}
}

func TestReadRefusesWhatIsNotAManifest(t *testing.T) {
	file := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(file, []byte(`{"services":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		t.Fatal("JSON needs no Compose")
		return nil, nil
	}
	if _, err := Read(t.Context(), run, file); err == nil || !strings.Contains(err.Error(), "requires an x-devstack mapping") {
		t.Errorf("%v", err)
	}
	if _, err := ParseValues([]byte("{\"A\":\"\xff\"}")); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("%v", err)
	}
}
