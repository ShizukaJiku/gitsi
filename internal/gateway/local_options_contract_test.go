package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalOptionsResolvesDefaultsAndEnvironment(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", "")
	t.Setenv("GITSI_GATEWAY_CONTROL", "")
	t.Setenv("GITSI_GATEWAY_NETWORKS", "networks.json")
	o, err := LocalOptions()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	wantDirectory := filepath.Join(home, ".gitsi", "gateway")
	if o.Directory != wantDirectory || o.Control != "127.0.0.1:9182" || o.Networks != "networks.json" {
		t.Fatalf("default options = %+v", o)
	}
	t.Setenv("GITSI_GATEWAY_DIR", "custom-gateway")
	t.Setenv("GITSI_GATEWAY_CONTROL", "[::1]:9222")
	o, err = LocalOptions()
	if err != nil {
		t.Fatal(err)
	}
	if o.Directory != "custom-gateway" || o.Control != "[::1]:9222" {
		t.Fatalf("configured options = %+v", o)
	}
}

func TestLocalOptionsRejectsNonLoopbackControl(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_CONTROL", "0.0.0.0:9182")
	if _, err := LocalOptions(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback control error = %v", err)
	}
}
