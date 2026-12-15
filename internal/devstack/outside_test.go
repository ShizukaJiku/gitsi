package devstack

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOutsideHostsNamesOnlyUndeclaredRemoteHosts(t *testing.T) {
	e := fixture(t)
	e.Env = "dev"
	e.Manifest.Environments["dev"] = Environment{Targets: map[string]Target{"cache": {Bindings: map[string]Binding{"api": {Env: map[string]string{"CACHE_HOST": "x"}}}}}}
	var model composeModel
	if err := json.Unmarshal([]byte(`{"services":{"db":{"container_name":"ds-db"},"api":{"environment":{
		"CACHE_HOST":"cache.dev.corp","ROLES_URL":"jdbc:oracle:thin:@roles-db.dev.corp:1521:X","DB":"jdbc:postgresql://db:5432/a",
		"AUDIT":"http://ds-db:8080/x","KAFKA":"kafka.dev.corp:9093,db:9092","CLASS":"com.example.Handler","LOCAL":"http://127.0.0.1:1",
		"API_HOST":"api.dev.corp","SECRET":"abc.def","MAIL_FROM":"no-reply@example.invalid"}}}}`), &model); err != nil {
		t.Fatal(err)
	}
	p := Plan{Components: []Planned{{Name: "api", Compose: "sample/api"}}, effectiveGroups: map[string]effectiveGroup{"sample": {model: model}}}
	got := strings.Join(e.outsideHosts(p), "\n")
	for _, want := range []string{"roles-db.dev.corp (api ROLES_URL)", "kafka.dev.corp (api KAFKA)", "api.dev.corp (api API_HOST)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if len(e.outsideHosts(p)) != 3 {
		t.Errorf("unexpected hosts:\n%s", got)
	}
}
