package devstack

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestManifestParallelBounds(t *testing.T) {
	for parallel, ok := range map[int]bool{-1: false, 0: true, 1: true, 32: true, 33: false} {
		m := minimalManifest()
		m.Parallel = parallel
		if err := m.validate(); (err == nil) != ok {
			t.Errorf("parallel %d: %v", parallel, err)
		}
	}
}

func TestParallelFromTheEnvironment(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_PARALLEL", "")
	byDefault := buildParallel()
	for value, want := range map[string]int{"0": byDefault, "1": 1, "16": 16, "17": byDefault, "x": byDefault} {
		t.Setenv("GITSI_DEVSTACK_PARALLEL", value)
		if got := buildParallel(); got != want {
			t.Errorf("%q: %d, want %d", value, got, want)
		}
	}
}

func TestRemoteTargetPortBounds(t *testing.T) {
	for port, ok := range map[int]bool{-1: false, 0: false, 1: true, 65535: true, 65536: false} {
		m := minimalManifest()
		m.Mode = "hub"
		m.Environments = map[string]Environment{"dev": {Targets: map[string]Target{"api": {AddressVar: "API", Port: port, Protocol: "TCP", Network: "net"}}}}
		err := m.validate()
		if refused := err != nil && strings.Contains(err.Error(), "invalid remote target"); refused == ok {
			t.Errorf("port %d: %v", port, err)
		}
	}
}

// 0 asks the system for any free port.
func TestDebugPortBounds(t *testing.T) {
	for port, ok := range map[int]bool{-1: false, 0: true, 65536: false} {
		got, err := availableDebugPort(port, 0)
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "debug port must be between 1 and 65535 (0 for any free port)") || ok && got == 0 {
			t.Errorf("port %d: %d %v", port, got, err)
		}
	}
	for _, port := range []int{1, 65535} { // taken as given, whether or not it is free here
		if got, err := availableDebugPort(port, port); err != nil || got != port {
			t.Errorf("port %d: %d %v", port, got, err)
		}
	}
}

func TestPatchedTreesLiveSevenDays(t *testing.T) {
	work := t.TempDir()
	trees := map[string]time.Duration{"six-days": 6 * 24 * time.Hour, "eight-days": 8 * 24 * time.Hour}
	for name, age := range trees {
		dir := filepath.Join(work, "patches", "edge", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	Engine{Work: work}.prunePatches()
	for name, age := range trees {
		_, err := os.Stat(filepath.Join(work, "patches", "edge", name))
		if kept := err == nil; kept != (age < 7*24*time.Hour) {
			t.Errorf("%s: kept = %v", name, kept)
		}
	}
}

// A value that names a whole disk or a home folder is not project data.
func TestMovedFolderFileLimit(t *testing.T) {
	root := t.TempDir()
	write := func(i int) {
		if err := os.WriteFile(filepath.Join(root, "f"+strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5000 {
		write(i)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if files, _, _, err := movedFiles(root, info); err != nil || len(files) != 5000 {
		t.Fatalf("5000 files: %d %v", len(files), err)
	}
	write(5000)
	if _, _, _, err := movedFiles(root, info); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("more than %d files", 5000)) {
		t.Fatalf("5001 files: %v", err)
	}
}
