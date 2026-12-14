package devstack

import (
	"strings"
	"testing"
)

func TestRouteConfigRejectsConflictingStreamBindings(t *testing.T) {
	targets := map[string]Target{"db": {Port: 9911}, "cache": {Port: 9912}}
	plan := Plan{Components: []Planned{{Name: "db", Kind: "remote"}, {Name: "cache", Kind: "remote"}}}
	for _, tc := range []struct {
		name   string
		routes map[string]Route
		want   string
	}{
		{
			name:   "duplicate local port",
			routes: map[string]Route{"one": {Listen: 9443, Local: "db:443"}, "two": {Listen: 9443, Local: "cache:443"}},
			want:   "duplicate stream port 9443",
		},
		{
			name:   "plain and TLS share a port",
			routes: map[string]Route{"plain": {Listen: 9443, Local: "db:443"}, "db": {Listen: 9443, TLSNameVar: "DB_TLS"}},
			want:   "stream port 9443 is already in use",
		},
		{
			name:   "TLS hostname assigned to separate destinations",
			routes: map[string]Route{"db": {Listen: 9443, TLSNameVar: "DB_TLS"}, "cache": {Listen: 9443, TLSNameVar: "CACHE_TLS"}},
			want:   "TLS hostname is already assigned",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Engine{
				Env: "dev",
				Manifest: Manifest{Routing: &Routing{Address: "gateway", Routes: tc.routes},
					Environments: map[string]Environment{"dev": {Targets: targets}}},
				Private: map[string]string{"DB_TLS": "internal.test", "CACHE_TLS": "Internal.Test"},
			}
			if config, err := e.routeConfig(plan); err == nil || !strings.Contains(err.Error(), tc.want) || len(config) != 0 {
				t.Fatalf("route output %q, error %v, want %q", config, err, tc.want)
			}
		})
	}
}
