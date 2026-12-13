package devstack

import (
	"strings"
	"testing"
)

func TestValidateToolsReportsMissingSourcesAndJDK(t *testing.T) {
	path := t.TempDir()
	t.Setenv("PATH", path)
	t.Setenv("JAVA_HOME", "")
	t.Setenv("JDK_17", "")
	e := Engine{Manifest: Manifest{
		Setup: []Step{{Tools: []string{"setup-only", "shared-tool"}}},
		Components: map[string]Component{
			"api": {Build: &Build{Tools: []string{"build-only", "shared-tool", "mvn"}, Maven: &MavenImage{Java: "17"}}},
		},
	}}
	p := Plan{Revisions: map[string]string{"app": "0123456789abcdef0123456789abcdef01234567"},
		Components: []Planned{{Name: "api", Compose: "sample/api"}},
	}
	err := e.validateTools(t.Context(), p)
	if err == nil {
		t.Fatal("missing build tools and JDK were accepted")
	}
	for _, want := range []string{
		"repositories: git was not found",
		"project setup: setup-only was not found",
		"api: build-only was not found",
		"api: shared-tool was not found",
		"api: mvn was not found",
		"api: there is no working Java in this session",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("validateTools error %q does not contain %q", err, want)
		}
	}
}
