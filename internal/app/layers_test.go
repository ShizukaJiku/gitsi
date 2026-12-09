package app

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A module that imports another one couples two commands that app composes separately (CONTRIBUTING: shared code goes to an
// internal/ package, and a handler reaches another module as a function from app). Nothing else would catch it: it compiles.
func TestNoModuleImportsAnotherModule(t *testing.T) {
	const prefix = "github.com/ShizukaJiku/gitsi/internal/modules/"
	dir := filepath.Join("..", "modules")
	mods, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, m := range mods {
		if !m.IsDir() {
			continue
		}
		files, err := filepath.Glob(filepath.Join(dir, m.Name(), "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if other, ok := strings.CutPrefix(path, prefix); ok && strings.Split(other, "/")[0] != m.Name() {
					t.Errorf("%s imports the module %s: move the shared code to an internal/ package, or pass it as a function from app", f, path)
				}
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no module files found: the test no longer looks where the modules are")
	}
}
