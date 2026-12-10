package devstack

import (
	"strings"
	"testing"
)

func TestSecondLockNamesTheHolder(t *testing.T) {
	work := t.TempDir()
	Holder = "edge pc@desk: debug"
	t.Cleanup(func() { Holder = "" })
	release, err := lock(work)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lock(work)
	if err == nil || !strings.Contains(err.Error(), "another operation is deploying") || !strings.Contains(err.Error(), "edge pc@desk: debug") {
		t.Fatalf("second lock error = %v", err)
	}
	release()
	again, err := lock(work)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}
