package watch

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveWatchStateReportsAtomicWriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := &Client{StatePath: filepath.Join(blocker, "state.json")}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	client.save(state{Heads: map[string]string{"repo/main": "abc"}})
	_ = w.Close()
	os.Stderr = oldStderr
	output, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !strings.Contains(string(output), "warning: could not save watch's state") {
		t.Fatalf("save warning = %q, err %v", output, err)
	}
}

func TestAuditCallsOptionalObserver(t *testing.T) {
	var gotAction, gotDetail string
	client := &Client{Audit: func(action, detail string) { gotAction, gotDetail = action, detail }}
	client.audit("watch.connect", "hub-version")
	if gotAction != "watch.connect" || !strings.Contains(gotDetail, "hub-version") {
		t.Fatalf("audit got (%q, %q)", gotAction, gotDetail)
	}
	(&Client{}).audit("ignored", "")
}
