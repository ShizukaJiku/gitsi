//go:build !windows

package layout

import "testing"

func TestShortPathIsUnavailableOutsideWindows(t *testing.T) {
	if got := shortPath("/home/user"); got != "" {
		t.Fatalf("shortPath() = %q", got)
	}
}
