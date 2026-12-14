package provision

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/layout"
)

func TestPrintLayoutListsHubLocations(t *testing.T) {
	var out strings.Builder
	printLayout(&out, layout.Layout{Repos: "C:/hub/repos", Mailbox: "C:/hub/mailbox", Binary: "C:/hub/gitsi.exe"})
	for _, want := range []string{"repos:    C:/hub/repos", "mailbox:  C:/hub/mailbox", "gitsi:    C:/hub/gitsi.exe"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("layout output misses %q: %s", want, out.String())
		}
	}
}
