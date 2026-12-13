package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type brokenReader struct{ sentHeader bool }

func (r *brokenReader) Read(p []byte) (int, error) {
	if !r.sentHeader {
		r.sentHeader = true
		return copy(p, "mode: set\n"), nil
	}
	return 0, errors.New("read failed")
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestProfileMergeUnionsPlatformCoverageAndNormalizesPaths(t *testing.T) {
	p := profile{}
	if err := p.merge(strings.NewReader("mode: atomic\nC:\\repo\\x.go:1.1,2.1 3 0\n")); err != nil {
		t.Fatal(err)
	}
	if err := p.merge(strings.NewReader("mode: set\nC:/repo/x.go:1.1,2.1 3 1\nC:/repo/y.go:2.1,3.1 2 0\n")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	hit, total, err := p.report(&out)
	if err != nil || hit != 3 || total != 5 {
		t.Fatalf("report totals = %d/%d, %v", hit, total, err)
	}
	want := "mode: set\nC:/repo/x.go:1.1,2.1 3 1\nC:/repo/y.go:2.1,3.1 2 0\n"
	if out.String() != want {
		t.Fatalf("profile = %q, want %q", out.String(), want)
	}
}

func TestProfileMergeRejectsInvalidAndInconsistentProfiles(t *testing.T) {
	for _, input := range []string{
		"mode: nope\nx.go:1.1,2.1 1 1\n",
		"mode: set\nnot a coverage record\n",
		"mode: set\nx.go:1.1,2.1 bad 1\n",
		"mode: set\nx.go:1.1,2.1 1 -1\n",
		"mode: set\n",
	} {
		if err := (profile{}).merge(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	p := profile{}
	if err := p.merge(strings.NewReader("mode: set\nx.go:1.1,2.1 1 0\n")); err != nil {
		t.Fatal(err)
	}
	if err := p.merge(strings.NewReader("mode: count\nx.go:1.1,2.1 2 1\n")); err == nil {
		t.Fatal("accepted inconsistent statement counts")
	}
	if err := (profile{}).merge(&brokenReader{}); err == nil || !strings.Contains(err.Error(), "read failed") {
		t.Fatalf("reader error returned %v", err)
	}
	if _, _, err := p.report(brokenWriter{}); err == nil || !strings.Contains(err.Error(), "write failed") {
		t.Fatalf("writer error returned %v", err)
	}
}

func TestCoverageGateUsesExactNinetyFivePercentBoundary(t *testing.T) {
	if !meetsTarget(19, 20) || meetsTarget(18, 20) || meetsTarget(0, 0) {
		t.Fatal("coverage gate did not enforce 95 percent")
	}
}

func TestRunWritesUnionAndRejectsBelowTarget(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	input := filepath.Join(dir, "coverage.out")
	if err := os.WriteFile(input, []byte("mode: set\na.go:1.1,2.1 20 0\na.go:2.1,3.1 18 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{input}); err == nil || !strings.Contains(err.Error(), "below 95%") {
		t.Fatalf("run below target returned %v", err)
	}
	profile, err := os.ReadFile("project-coverage.out")
	if err != nil || !strings.Contains(string(profile), "a.go:2.1,3.1 18 1") {
		t.Fatalf("written report %q, error %v", profile, err)
	}
	if err := os.WriteFile(input, []byte("mode: set\na.go:1.1,2.1 20 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{input}); err != nil {
		t.Fatalf("run above target: %v", err)
	}
	if err := run([]string{filepath.Join(dir, "missing.out")}); err == nil {
		t.Fatal("missing profile was accepted")
	}
	if err := os.WriteFile(input, []byte("invalid profile"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{input}); err == nil || !strings.Contains(err.Error(), "invalid coverage header") {
		t.Fatalf("invalid profile returned %v", err)
	}
	if err := run(nil); err == nil || !strings.Contains(err.Error(), "no statements") {
		t.Fatalf("empty input returned %v", err)
	}
	if err := os.Remove("project-coverage.out"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("project-coverage.out", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, []byte("mode: set\na.go:1.1,2.1 20 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{input}); err == nil {
		t.Fatal("writing the output over a directory succeeded")
	}
}

func TestMainRunsTheCoverageCommand(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	input := filepath.Join(dir, "coverage.out")
	if err := os.WriteFile(input, []byte("mode: set\na.go:1.1,2.1 20 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldArgs := os.Args
	os.Args = []string{"coverage", input}
	t.Cleanup(func() { os.Args = oldArgs })
	main()
}
