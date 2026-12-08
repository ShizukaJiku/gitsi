package devstack

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRestoreServiceKeepsOnlyItsComposeResources(t *testing.T) {
	saved := composeSnapshot{
		Services: map[string]json.RawMessage{
			"api": json.RawMessage(`{
				"networks":{"private":null},
				"volumes":[{"type":"volume","source":"data"},{"type":"bind","source":"/host/input"}],
				"secrets":[{"source":"api-key"}]
			}`),
		},
		Fields: map[string]json.RawMessage{
			"networks": json.RawMessage(`{"private":{"name":"private"},"other":{"name":"old-other"}}`),
			"volumes":  json.RawMessage(`{"data":{"name":"api-data"},"unused":{"name":"old-unused"}}`),
			"secrets":  json.RawMessage(`{"api-key":{"file":"/saved/key"}}`),
		},
	}
	current := composeSnapshot{Fields: map[string]json.RawMessage{
		"networks": json.RawMessage(`{"other":{"name":"new-other"}}`),
		"volumes":  json.RawMessage(`{"unused":{"name":"new-unused"}}`),
	}}
	if _, err := current.restoreService(saved, "api"); err != nil {
		t.Fatal(err)
	}
	checks := map[string]string{
		"networks": `{"other":{"name":"new-other"},"private":{"name":"private"}}`,
		"volumes":  `{"data":{"name":"api-data"},"unused":{"name":"new-unused"}}`,
		"secrets":  `{"api-key":{"file":"/saved/key"}}`,
	}
	for field, want := range checks {
		if got := string(current.Fields[field]); got != want {
			t.Errorf("%s = %s, want %s", field, got, want)
		}
	}
	current.Fields["volumes"] = json.RawMessage(`{"data":{"name":"replacement"}}`)
	if _, err := current.restoreService(saved, "api"); err == nil || !strings.Contains(err.Error(), "volumes entry data changed") {
		t.Fatalf("wanted a conflict for the retained service's volume, got %v", err)
	}
}
