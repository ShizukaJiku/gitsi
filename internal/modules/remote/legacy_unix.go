//go:build !windows

package remote

import (
	"context"
	"os"
)

func legacyJob(string) (Job, error) { return Job{}, os.ErrNotExist }
func isLegacyJob(string) bool       { return false }
func stopLegacyJob(context.Context, string) (stopResult, error) {
	return stopResult{"not-running"}, nil
}
