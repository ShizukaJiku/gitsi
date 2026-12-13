//go:build windows

package provision

import "testing"

func TestIsAdminReportsCurrentProcessToken(t *testing.T) {
	// The result depends on how the test process was started; the contract is a safe boolean query.
	_ = IsAdmin()
}
