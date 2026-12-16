package remote

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func init() {
	// sendResult starts the test executable as its child in these tests. Exit
	// before testing.Main parses the helper's positional arguments.
	switch os.Getenv("GITSI_SEND_RESULT_HELPER") {
	case "success":
		fmt.Fprint(os.Stdout, "result sent")
		os.Exit(0)
	case "args": // what the hub's gitsi was asked
		fmt.Fprint(os.Stdout, strings.Join(os.Args[1:], " "))
		os.Exit(0)
	case "failure":
		fmt.Fprint(os.Stdout, "send rejected")
		os.Exit(7)
	}
}

func TestSendResultReportsChildOutputAndError(t *testing.T) {
	target := filepath.Join(t.TempDir(), "result.zip")
	if err := os.WriteFile(target, []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_SEND_RESULT_HELPER", "success")
	got, err := sendResult(context.Background(), os.Args[0], target, "")
	if err != nil || got != "result sent" {
		t.Fatalf("successful send = %q, %v", got, err)
	}
	t.Setenv("GITSI_SEND_RESULT_HELPER", "failure")
	got, err = sendResult(context.Background(), os.Args[0], target, "")
	if err == nil || got != "send rejected" {
		t.Fatalf("failed send = %q, %v", got, err)
	}
	if strings.Contains(got, target) {
		t.Fatalf("child output unexpectedly contains target path: %q", got)
	}
}

// With the shared mailbox the result is for the edge that asked for it only, not for every edge.
func TestSendResultIsForTheEdgeThatAsked(t *testing.T) {
	target := filepath.Join(t.TempDir(), "result.zip")
	if err := os.WriteFile(target, []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_SEND_RESULT_HELPER", "args")
	if got, err := sendResult(context.Background(), os.Args[0], target, "me@laptop"); err != nil || got != "send -to me@laptop "+target {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := sendResult(context.Background(), os.Args[0], target, ""); got != "send "+target {
		t.Fatalf("without the shared mailbox: %q", got)
	}
}
