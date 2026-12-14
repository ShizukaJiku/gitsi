package opsrelay

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRunReturnsWhenEndpointDirectoryCannotBeCreated(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Relay{Dir: filepath.Join(blocker, "ops"), Hub: "edge@hub:22"}
	if err := r.Run(context.Background()); err == nil {
		t.Fatal("relay started with an endpoint path under a regular file")
	}
}
