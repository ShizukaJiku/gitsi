package devstack_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

// ValidateTargets checks configuration without connecting to the destination.
func TestTargetValidationContract(t *testing.T) {
	const dns = "mail.example.test:443"
	for _, tc := range []struct {
		name, address, transport, tlsName, path, invalidKey string
	}{
		{"DNS supplies TLS identity", dns, "https", "", "/ready?detail=1", ""},
		{"explicit IPv4 identity", "192.0.2.1:443", "https", "mail.example.test", "", ""},
		{"explicit IPv6 identity", "[2001:db8::1]:465", "smtps", "mail.example.test", "", ""},
		{"plain SMTP needs no TLS identity", "192.0.2.1:25", "smtp", "", "", ""},
		{"minimum port", "mail.example.test:1", "smtp", "", "", ""},
		{"maximum port", "mail.example.test:65535", "smtp", "", "", ""},
		{"missing address", "", "https", "", "", "ENDPOINT"},
		{"missing port", "mail.example.test", "smtp", "", "", "ENDPOINT"},
		{"port zero", "mail.example.test:0", "smtp", "", "", "ENDPOINT"},
		{"port overflow", "mail.example.test:65536", "smtp", "", "", "ENDPOINT"},
		{"unknown transport", dns, "ftp", "", "", "TRANSPORT"},
		{"TLS over IP needs identity", "192.0.2.1:443", "https", "", "", "TLS_NAME"},
		{"invalid identity", dns, "https", "bad name", "", "TLS_NAME"},
		{"relative path", dns, "https", "", "ready", "HEALTH_PATH"},
		{"authority in path", dns, "https", "", "//other.example.test", "HEALTH_PATH"},
		{"line break in path", dns, "https", "", "/ready\r\n", "HEALTH_PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := devstack.Target{AddressVar: "ENDPOINT", Check: &devstack.TargetCheck{
				Kind: "mail", TransportVar: "TRANSPORT", TLSNameVar: "TLS_NAME", PathVar: "HEALTH_PATH",
			}}
			engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Environments: map[string]devstack.Environment{
				"dev": {Targets: map[string]devstack.Target{"mail": target}},
			}}, EdgeValues: map[string]string{"ENDPOINT": tc.address, "TRANSPORT": tc.transport, "TLS_NAME": tc.tlsName, "HEALTH_PATH": tc.path}}
			plan := devstack.Plan{Components: []devstack.Planned{{Name: "mail", Kind: "remote"}}}
			err := engine.ValidateTargets(plan)
			if tc.invalidKey == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var key *devstack.KeyError
			if !errors.As(err, &key) || key.Key != tc.invalidKey {
				t.Fatalf("expected an actionable error for %s, got %v", tc.invalidKey, err)
			}
			if value := engine.EdgeValues[tc.invalidKey]; value != "" && strings.Contains(err.Error(), value) {
				t.Error("diagnostic disclosed the configured value")
			}
		})
	}
}

func TestSelectedKeysContract(t *testing.T) {
	target := devstack.Target{AddressVar: "LAB_HOST", Check: &devstack.TargetCheck{Kind: "https", TLSNameVar: "LAB_TLS"}}
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{
		Environments: map[string]devstack.Environment{"dev": {Targets: map[string]devstack.Target{"web": target, "unused": {AddressVar: "OTHER_HOST"}}}},
	}, EdgeValues: map[string]string{"LAB_HOST": "192.0.2.1:443", "LAB_TLS": ""}}
	plan := devstack.Plan{Components: []devstack.Planned{{Name: "web", Kind: "remote"}}}
	if !maps.Equal(e.EdgeKeys(plan), map[string]bool{"LAB_HOST": true, "LAB_TLS": false}) {
		t.Fatal("expected only selected address and missing TLS identity")
	}
	e.EdgeValues["LAB_HOST"] = "web.example.test:443"
	if !maps.Equal(e.EdgeKeys(plan), map[string]bool{"LAB_HOST": true}) {
		t.Fatal("DNS endpoint should supply its own TLS identity")
	}
}
