//go:build !windows

package provision

import "testing"

func TestOtherPlatformsCannotProvisionWindowsHubs(t *testing.T) {
	if IsAdmin() {
		t.Fatal("non-Windows platform reported Windows administrator access")
	}
}
