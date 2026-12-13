//go:build !windows

package remote

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestLegacyWindowsJobsAreUnavailableOutsideWindows(t *testing.T) {
	if isLegacyJob("job") {
		t.Fatal("Unix reported a legacy Windows job")
	}
	if _, err := legacyJob("job"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacyJob() = %v", err)
	}
	if got, err := stopLegacyJob(context.Background(), "job"); err != nil || got.Outcome != "not-running" {
		t.Fatalf("stopLegacyJob() = %+v, %v", got, err)
	}
}
