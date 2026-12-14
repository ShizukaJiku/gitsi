package repo

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestCompleteReposOnlyListsBareHubRepositoriesWithoutArguments(t *testing.T) {
	repos, err := os.MkdirTemp(".", "repo-list-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repos) })
	for _, name := range []string{"alpha.git", "notes.txt", "folder"} {
		path := filepath.Join(repos, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env, _ := newEnv("")
	env.Config.Role = config.RoleHub
	env.Config.ReposDir = filepath.ToSlash(repos)
	if got := completeRepos(t.Context(), env, []string{"alpha"}); got != nil {
		t.Fatalf("completion after an argument = %v", got)
	}
	if got, want := completeRepos(t.Context(), env, nil), []string{"alpha"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("completion = %v, want %v", got, want)
	}
}
