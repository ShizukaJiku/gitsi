package devstack

import (
	"strings"
	"testing"
)

func TestBuildGraphRejectsInvalidComposeRelationships(t *testing.T) {
	tests := []struct {
		name       string
		components map[string]Component
		targets    map[string]Target
		model      string
		want       string
	}{
		{
			name:       "missing service",
			components: map[string]Component{"api": {Group: "app", Service: "api"}},
			model:      `{"services":{}}`, want: "Compose service app/api is missing",
		},
		{
			name:       "manifest image differs",
			components: map[string]Component{"api": {Group: "app", Service: "api", Image: "example/api:v1"}},
			model:      `{"services":{"api":{"image":"example/api:v2"}}}`,
			want:       `manifest image "example/api:v1" disagrees with Compose image "example/api:v2"`,
		},
		{
			name:       "undeclared dependency",
			components: map[string]Component{"api": {Group: "app", Service: "api"}},
			model:      `{"services":{"api":{"depends_on":{"database":{}}}}}`,
			want:       `Compose dependency "database" must be declared as a component`,
		},
		{
			name: "local service depends on remote target",
			components: map[string]Component{
				"api":      {Group: "app", Service: "api"},
				"database": {Group: "app", Service: "database"},
			},
			targets: map[string]Target{"database": {AddressVar: "DB_URL"}},
			model:   `{"services":{"api":{"depends_on":{"database":{}}},"database":{}}}`,
			want:    `Compose requires local service database, but dev resolves it remotely`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := memoryEngine("dev", tt.components, tt.targets)
			_, err := e.buildGraph(loadedModels(t, tt.model))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("buildGraph error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}
