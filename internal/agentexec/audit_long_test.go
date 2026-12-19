package agentexec

import (
	"strings"
	"testing"
)

// What follows the cut is still told apart: the record says how long the command was and its hash.
func TestLongCommandsLeaveDifferentRecords(t *testing.T) {
	head := strings.Repeat("a", maxAudited)
	one, two := auditedLine(head+"rm one"), auditedLine(head+"rm two")
	if one == two || !strings.Contains(one, "506 bytes") || !strings.Contains(one, "sha256=") || strings.Contains(one, "rm one") {
		t.Fatalf("%q\n%q", one, two)
	}
	if auditedLine("short") != "short" {
		t.Fatal("a short command is kept as it is")
	}
}
