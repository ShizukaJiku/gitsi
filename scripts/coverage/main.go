// Command coverage unions Go coverage profiles by source range across operating systems.
package main

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type block struct {
	statements int
	covered    bool
}
type profile map[string]block

var record = regexp.MustCompile(`^(.+:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+) ([0-9]+) ([0-9]+)$`)

func (p profile) merge(r io.Reader) error {
	lines := bufio.NewScanner(r)
	if !lines.Scan() || !slices.Contains([]string{"mode: set", "mode: count", "mode: atomic"}, lines.Text()) {
		return fmt.Errorf("invalid coverage header")
	}
	rows := 0
	for lines.Scan() {
		fields := record.FindStringSubmatch(lines.Text())
		if fields == nil {
			return fmt.Errorf("invalid coverage record %q", lines.Text())
		}
		key := strings.ReplaceAll(fields[1], `\`, "/")
		n, err := strconv.Atoi(fields[2])
		if err != nil {
			return err
		}
		count, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil {
			return err
		}
		old, exists := p[key]
		if exists && old.statements != n {
			return fmt.Errorf("inconsistent statement count for %s", key)
		}
		p[key] = block{n, old.covered || count > 0}
		rows++
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("empty coverage profile")
	}
	return nil
}

func (p profile) report(w io.Writer) (hit, total int, err error) {
	out := bufio.NewWriter(w)
	fmt.Fprintln(out, "mode: set")
	for _, key := range slices.Sorted(maps.Keys(p)) {
		b := p[key]
		total += b.statements
		count := 0
		if b.covered {
			hit += b.statements
			count = 1
		}
		fmt.Fprintln(out, key, b.statements, count)
	}
	return hit, total, out.Flush()
}

func meetsTarget(hit, total int) bool { return total > 0 && 100*hit >= 95*total }

func run(paths []string) error {
	p := profile{}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = p.merge(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	out, err := os.Create("project-coverage.out")
	if err != nil {
		return err
	}
	hit, total, err := p.report(out)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if total == 0 {
		return fmt.Errorf("no statements measured")
	}
	fmt.Printf("Project coverage %d/%d (%.3f%%), minimum 95%%\n", hit, total, 100*float64(hit)/float64(total))
	if !meetsTarget(hit, total) {
		return fmt.Errorf("project coverage below 95%%")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
