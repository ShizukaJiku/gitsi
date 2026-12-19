package hubop

import (
	"fmt"
	"testing"
)

// Only the last five lines of the hub's stderr are kept for the error message.
func TestStderrKeepsTheLastFiveLines(t *testing.T) {
	s := &stderrLines{}
	for i := range 7 {
		fmt.Fprintf(s, "line %d\n", i)
	}
	if len(s.last) != 5 || s.last[0] != "line 2" || s.last[4] != "line 6" {
		t.Fatalf("%q", s.last)
	}
}
