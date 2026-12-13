package devstackcmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestImportConfigInputFailures(t *testing.T) {
	e := devstack.Engine{Env: "dev", Work: t.TempDir(), Manifest: devstack.Manifest{Project: "p", Mode: "local", Environments: map[string]devstack.Environment{"dev": {Private: "private.json"}}}}
	if err := importConfig(t.Context(), &module.Env{}, e, false, "", filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing input file error = %v", err)
	}
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"invalid JSON", "{", "JSON string map"},
		{"empty values", "{}", "provide a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := importConfig(t.Context(), &module.Env{Stdin: strings.NewReader(tc.input)}, e, false, "", "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("importConfig error = %v, want %q", err, tc.want)
			}
		})
	}
	tooMuch := strings.NewReader(strings.Repeat(" ", (1<<20)+1))
	if err := importConfig(t.Context(), &module.Env{Stdin: tooMuch}, e, false, "", ""); err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
		t.Fatalf("oversized input error = %v", err)
	}
}

func TestImportConfigJSONOutputAndStoreRefusal(t *testing.T) {
	e := devstack.Engine{Env: "dev", Work: t.TempDir(), Manifest: devstack.Manifest{Project: "p", Mode: "local", Environments: map[string]devstack.Environment{"dev": {Private: "private.json"}}}}
	var out bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader(`{"TOKEN":"private"}`), Stdout: &out, JSON: true}
	if err := importConfig(t.Context(), env, e, false, "", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"imported": 1`) || strings.Contains(out.String(), "private") {
		t.Fatalf("JSON import response leaked value or omitted count: %q", out.String())
	}
	raw, err := os.ReadFile(filepath.Join(e.Work, "private.json"))
	if err != nil || !strings.Contains(string(raw), `"TOKEN": "private"`) {
		t.Fatalf("stored values %q, %v", raw, err)
	}

	// A hub-side import of an edge-only key is rejected before its private store is updated.
	e.Work = t.TempDir()
	e.Manifest = devstack.Manifest{Project: "p", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Targets: map[string]devstack.Target{"mq": {AddressVar: "MQ_ADDR"}},
	}}}
	err = importConfig(t.Context(), &module.Env{Stdin: strings.NewReader(`{"MQ_ADDR":"h:1"}`)}, e, false, "", "")
	if err == nil || !strings.Contains(err.Error(), "belong(s) to the edge") {
		t.Fatalf("wrong-scope import error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.Work, "hub-dev.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong-scope import wrote a store: %v", err)
	}
}

func TestConfigTemplateWriteErrors(t *testing.T) {
	closed := &failedWriter{}
	if err := writeTemplate(&module.Env{Stdout: closed}, "", []byte("data")); err == nil {
		t.Fatal("stdout write failure was ignored")
	}
	// Directories cannot be opened as exclusive regular output files.
	dir := t.TempDir()
	if err := writeTemplate(&module.Env{}, dir, []byte("data")); err == nil {
		t.Fatal("directory output unexpectedly succeeded")
	}
	if err := writeConfigTemplate(&module.Env{Stdout: io.Discard}, "", "env", map[string]bool{"SET": true}, nil); err != nil {
		t.Fatalf("empty env template: %v", err)
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
