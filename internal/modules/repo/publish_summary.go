package repo

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// summary shows how many commits go from one commit to another, whose they are and how much they change.
func (p *publication) summary(ctx context.Context, out io.Writer, label, from, to string) error {
	commits, err := p.lines(ctx, "rev-list", to, "^"+from)
	if err != nil {
		return err
	}
	stat, err := p.g.Out(ctx, "diff", "--shortstat", from+"..."+to, "--")
	if err != nil {
		return err
	}
	if stat == "" {
		stat = "no changes"
	}
	fmt.Fprintf(out, "%-8s %d commit(s), %s\n", label+":", len(commits), stat)
	for _, a := range p.authors(ctx, commits) {
		fmt.Fprintf(out, "         %s\n", a)
	}
	return nil
}

// authors returns the authors of the commits with how many are theirs, in order of appearance.
func (p *publication) authors(ctx context.Context, commits []string) []string {
	count := map[string]int{}
	var order []string
	// In batches: a branch with many commits does not fit in a Windows command line.
	for len(commits) > 0 {
		n := min(200, len(commits))
		args := append([]string{"show", "-s", "--no-show-signature", "--format=%an <%ae>"}, commits[:n]...)
		commits = commits[n:]
		list, err := p.lines(ctx, append(args, "--")...)
		if err != nil {
			continue
		}
		for _, a := range list {
			if a = printable(a); count[a] == 0 {
				order = append(order, a)
			}
			count[a]++
		}
	}
	for i, a := range order {
		order[i] = fmt.Sprintf("%s: %d", a, count[a])
	}
	return order
}

// printable removes control characters (an author name comes from outside and ends up on the terminal).
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}
