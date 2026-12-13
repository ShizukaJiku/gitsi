package mirrorcmd

import (
	"os"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestReadListRejectsUnreadableEmptyAndMalformedInputs(t *testing.T) {
	if _, err := readList(t.TempDir() + "\\missing.txt"); err == nil {
		t.Fatal("readList succeeded for a missing file")
	}
	for _, tc := range []struct{ name, body, want string }{
		{"empty", "\n  # comments only\n", "no mirror"},
		{"malformed", "# header\napp https://origin.test/app.git\n", "expected <name>"},
	} {
		path := t.TempDir() + "\\" + tc.name + ".txt"
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readList(path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("readList(%s) error = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestReadListRejectsConflictingOrigins(t *testing.T) {
	path := t.TempDir() + "\\mirrors.txt"
	body := "app https://one.test/app.git main\napp https://two.test/app.git release\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readList(path); err == nil || !strings.Contains(err.Error(), "already follows") {
		t.Fatalf("readList conflicting origins error = %v", err)
	}
}

func TestConfirmAcceptsOnlyExplicitYes(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  bool
	}{{"y\n", true}, {"YES\n", true}, {"n\n", false}, {"", false}} {
		if got := confirm(strings.NewReader(tc.input), &strings.Builder{}, "Continue?"); got != tc.want {
			t.Errorf("confirm(%q) = %t, want %t", tc.input, got, tc.want)
		}
	}
	if confirm(nil, &strings.Builder{}, "Continue?") {
		t.Fatal("confirm with no input accepted")
	}
}

func TestMergeDeduplicatesCaseInsensitiveBranchesWithoutMutatingInput(t *testing.T) {
	current := config.Mirror{Repos: []config.MirrorRepo{{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"main"}}}}
	requested := []config.MirrorRepo{{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"MAIN", "release"}}}
	got, err := merge(current, requested)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Repos[0].Branches, ",") != "main,release" {
		t.Fatalf("merged branches = %v", got.Repos[0].Branches)
	}
	if strings.Join(current.Repos[0].Branches, ",") != "main" || strings.Join(requested[0].Branches, ",") != "MAIN,release" {
		t.Fatalf("merge mutated inputs: current=%v requested=%v", current, requested)
	}
}
