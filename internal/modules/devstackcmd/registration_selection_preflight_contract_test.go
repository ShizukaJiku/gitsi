package devstackcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestSelectManifestRejectsAmbiguousAndUnsafeHubSelections(t *testing.T) {
	env := &module.Env{Config: config.Default()}
	for name, values := range map[string][2]string{
		"manifest and project together": {"devstack.yml", "shop"},
		"path as project":               {"", "../shop"},
	} {
		t.Run(name, func(t *testing.T) {
			filename, project := values[0], values[1]
			if _, _, err := selectManifest(t.Context(), env, filename, project); err == nil ||
				!strings.Contains(err.Error(), "use --project with a registered project name") {
				t.Fatalf("selectManifest(%q, %q) = %v", filename, project, err)
			}
		})
	}
}

func TestEdgeSelectManifestRequiresPairedHubForRegisteredProject(t *testing.T) {
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Policy.AllowExec = true
	env := &module.Env{Config: cfg}
	if _, _, err := selectManifest(t.Context(), env, "", "shop"); err == nil ||
		!strings.Contains(err.Error(), "a paired SSH hub is required") {
		t.Fatalf("registered edge manifest without paired transport = %v", err)
	}
}
