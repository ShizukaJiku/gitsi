package devstack

import (
	"context"
	"io"
	"slices"
	"testing"
)

func TestEdgeCheckMustProveTheNameTheContainersReceive(t *testing.T) {
	e := fixture(t)
	e.Env = "dev"
	e.Manifest.Environments["dev"] = Environment{Targets: map[string]Target{"cache": {AddressVar: "CACHE_ADDRESS",
		Check: &TargetCheck{Kind: "redis-tls", TLSNameVar: "CHECK_NAME"}, Bindings: map[string]Binding{"api": {Env: map[string]string{"CACHE_HOST": "x"}}}}}}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "config") {
			return []byte(`{"services":{"api":{"environment":{"CACHE_HOST":"Cache.dev.example.com"}}}}`), nil
		}
		return nil, nil
	}
	p := Plan{Components: []Planned{{Name: "cache", Kind: "remote"}, {Name: "api", Kind: "service"}}}
	e.EdgeValues = map[string]string{"CACHE_ADDRESS": "10.0.0.1:6380", "CHECK_NAME": "cache.dev.example.com"}
	e.CheckedTLSNames = e.CheckedNames(p)
	if got := e.wrongTLSNames(t.Context(), p); len(got) != 0 {
		t.Fatalf("the same name = %v", got)
	}
	e.EdgeValues["CHECK_NAME"] = "old.dev.example.com"
	e.CheckedTLSNames = e.CheckedNames(p)
	if got := e.wrongTLSNames(t.Context(), p); len(got) != 1 || got[0].Level != "blocking" {
		t.Fatalf("another name = %v", got)
	}
}
