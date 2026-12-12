package devstackcmd

import (
	"fmt"
	"io"
	"strings"
)

// The shared rendering rules for the devstack listings, so plan, status, config and the rest read the same way: aligned
// columns, titled and counted sections, and one "+N" truncation style. ASCII only (PowerShell 5.1 mangles UTF-8). JSON output
// never passes through here.

// columns aligns a table: every column but the last is padded to its widest cell, columns separated by two spaces, trailing
// space trimmed. Cells are ASCII (service names, keys), so a byte width is the display width.
func columns(rows [][]string) []string {
	var widths []int
	for _, r := range rows {
		for i := 0; i < len(r)-1; i++ { // the last column is free, never padded
			for len(widths) <= i {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], len(r[i]))
		}
	}
	out := make([]string, len(rows))
	for ri, r := range rows {
		var b strings.Builder
		for i, cell := range r {
			if i > 0 {
				b.WriteString("  ")
			}
			if i < len(r)-1 {
				fmt.Fprintf(&b, "%-*s", widths[i], cell)
			} else {
				b.WriteString(cell)
			}
		}
		out[ri] = strings.TrimRight(b.String(), " ")
	}
	return out
}

// writeSection writes a titled, counted block of aligned rows, indented, the way a deployment is grouped. An empty section
// writes nothing.
func writeSection(w io.Writer, title string, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "\n %s (%d)\n", title, len(rows))
	for _, line := range columns(rows) {
		fmt.Fprintf(w, "   %s\n", line)
	}
}

// andMore joins a list, keeping only the first keep items and marking how many more there are: "a, b, c +2". keep <= 0 keeps all.
func andMore(items []string, keep int) string {
	if keep > 0 && len(items) > keep {
		return strings.Join(items[:keep], ", ") + fmt.Sprintf(" +%d", len(items)-keep)
	}
	return strings.Join(items, ", ")
}
