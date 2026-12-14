package drop

import (
	"context"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestSSHOpenExplainsMissingHubConfiguration(t *testing.T) {
	sess, err := sshOpen(context.Background(), &module.Env{})
	if err == nil || sess != nil {
		t.Fatalf("sshOpen without a configured transport = %#v, %v", sess, err)
	}
}

func TestClipRootUsesInjectedDirectory(t *testing.T) {
	root := t.TempDir()
	got, err := (mod{clipDir: root}).clipRoot()
	if err != nil || got != root {
		t.Fatalf("clipRoot = %q, %v", got, err)
	}
}
