package devstackcmd

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestMatchServicesFiltersProjectsServicesAndRepositories(t *testing.T) {
	projects := []appliedProject{
		{Name: "shop", Environment: "dev", plan: &devstack.Plan{Components: []devstack.Planned{
			{Name: "api", Kind: "service", Repo: "orders"},
			{Name: "db", Kind: "service", Repo: "database"},
			{Name: "network", Kind: "network", Repo: "orders"},
		}}},
		{Name: "other", Environment: "qa", plan: &devstack.Plan{Components: []devstack.Planned{{Name: "api", Kind: "service", Repo: "orders"}}}},
		{Name: "registered", plan: nil},
	}
	for _, tc := range []struct {
		name, project, service string
		repos                  map[string]bool
		fromRepo               bool
		want                   []string
	}{
		{name: "all", want: []string{"shop/api", "shop/db", "other/api"}},
		{name: "project", project: "shop", want: []string{"shop/api", "shop/db"}},
		{name: "service", service: "api", want: []string{"shop/api", "other/api"}},
		{name: "repository", repos: map[string]bool{"orders": true}, fromRepo: true, want: []string{"shop/api", "other/api"}},
		{name: "project and service", project: "shop", service: "db", repos: map[string]bool{"orders": true}, fromRepo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matches := matchServices(projects, tc.project, tc.service, tc.repos, tc.fromRepo)
			var got []string
			for _, match := range matches {
				got = append(got, match.project.Name+"/"+match.item.Name)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("matches %v, want %v", got, tc.want)
			}
		})
	}
}

func TestChooseServiceAndNoninteractiveSelection(t *testing.T) {
	single := serviceMatch{project: appliedProject{Name: "shop"}, item: devstack.Planned{Name: "api"}}
	got, err := chooseService(&module.Env{}, []serviceMatch{single})
	if err != nil || got.item.Name != "api" {
		t.Fatalf("single match = %+v, %v", got, err)
	}
	if _, err := chooseService(&module.Env{}, nil); err == nil || !strings.Contains(err.Error(), "no applied service") {
		t.Fatalf("empty matches = %v", err)
	}
	multiple := []serviceMatch{
		{project: appliedProject{Name: "shop", Environment: "dev"}, item: devstack.Planned{Name: "api"}},
		{project: appliedProject{Name: "billing", Environment: "qa"}, item: devstack.Planned{Name: "worker"}},
	}
	if _, err := chooseService(&module.Env{Stdin: strings.NewReader("1\n")}, multiple); err == nil || !strings.Contains(err.Error(), "select --project and --service") {
		t.Fatalf("non-file stdin must not prompt: %v", err)
	}
	if _, err := chooseOne(&module.Env{JSON: true}, []string{"shop/api"}); err == nil {
		t.Fatal("JSON selection unexpectedly prompted")
	}
}

func TestIdeaConfigHonorsExplicitFlagAndProjectDirectory(t *testing.T) {
	dir := t.TempDir()
	var stderr strings.Builder
	env := &module.Env{Stderr: &stderr}
	if got := ideaConfig(env, dir, "shop", "api", 5005, true, false); got != "" {
		t.Fatalf("created config outside IntelliJ project: %s", got)
	}
	if got := ideaConfig(env, dir, "shop", "api", 5005, false, true); got != "" {
		t.Fatalf("created config when disabled: %s", got)
	}
	if got := ideaConfig(env, "", "shop", "api", 5005, true, true); got != "" {
		t.Fatalf("created config without working tree: %s", got)
	}
	if err := os.Mkdir(filepath.Join(dir, ".idea"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := ideaConfig(env, dir, "shop", "api", 5005, true, false)
	if got == "" {
		t.Fatal("IntelliJ project did not get a configuration")
	}
	if err := os.WriteFile(got, []byte("user-owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	if returned := ideaConfig(env, dir, "shop", "api", 5006, true, true); returned != "" || !strings.Contains(stderr.String(), "already exists") {
		t.Fatalf("existing user config returned %q and error output %q", returned, stderr.String())
	}
}

func TestExplicitIdeaTracksOnlyTheIdeaFlag(t *testing.T) {
	fs := flag.NewFlagSet("develop", flag.ContinueOnError)
	var idea bool
	fs.BoolVar(&idea, "idea", true, "write IDE configuration")
	if explicitIdea(fs) {
		t.Fatal("defaulted flag was considered explicit")
	}
	if err := fs.Parse([]string{"-idea=false"}); err != nil {
		t.Fatal(err)
	}
	if !explicitIdea(fs) || idea {
		t.Fatalf("explicit false flag not detected (value %v)", idea)
	}
}
