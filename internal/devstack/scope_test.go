package devstack

import "testing"

func TestKeyScopeSeparatesEdgeHubAndBoth(t *testing.T) {
	m := Manifest{
		Components: map[string]Component{"app": {Required: []string{"APP_PASSWORD"}}},
		Routing:    &Routing{Routes: map[string]Route{"redis": {TLSNameVar: "REDIS_TLS"}, "mq": {}}},
		Environments: map[string]Environment{"dev": {
			Required: map[string][]string{"app": {"APP_TOKEN"}},
			Targets: map[string]Target{
				"redis": {AddressVar: "REDIS_ADDR", Check: &TargetCheck{Kind: "redis-tls", TLSNameVar: "REDIS_TLS"}},
				"mq":    {AddressVar: "MQ_ADDR"},
			},
		}},
	}
	want := map[string]Scope{"REDIS_ADDR": ScopeEdge, "MQ_ADDR": ScopeEdge, "REDIS_TLS": ScopeBoth, "APP_PASSWORD": ScopeHub, "APP_TOKEN": ScopeHub}
	got := m.KeyScope("dev")
	if len(got) != len(want) {
		t.Fatalf("scope = %v", got)
	}
	for key, scope := range want {
		if got[key] != scope {
			t.Errorf("%s = %q, want %q", key, got[key], scope)
		}
	}
}
