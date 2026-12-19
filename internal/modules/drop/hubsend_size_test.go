package drop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// The hub refuses, before leaving anything, a folder that no receiver would extract.
func TestHubSendRefusesAFolderNoReceiverExtracts(t *testing.T) {
	r := newRig(t)
	old := maxUncompressed
	maxUncompressed = 100
	defer func() { maxUncompressed = old }()
	small, big := filepath.Join(r.home, "small.txt"), filepath.Join(r.home, "big")
	if err := os.MkdirAll(big, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, size := range map[string]int{small: 5, filepath.Join(big, "data"): 500} {
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := r.m.hubSend(context.Background(), r.hubEnv, []string{small, big})
	if err == nil || !strings.Contains(err.Error(), "uncompressed") {
		t.Fatalf("%v", err)
	}
	if items, err := store(r.hubEnv.Config).List(mailbox.Outbox); err != nil || len(items) != 0 {
		t.Fatalf("nothing is left half done: %v %v", items, err)
	}
}
