package mirrorcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestTheSameOriginInAnotherFormIsNoConflict(t *testing.T) {
	follows := func(url string) config.Mirror {
		return config.Mirror{Repos: []config.MirrorRepo{{Name: "app", URL: url, Branches: []string{"main"}}}}
	}
	for _, c := range []struct {
		old, new string
		same     bool
	}{
		{"https://git.test/team/app.git", "https://GIT.test/team/app/", true},
		{"git@git.test:team/app", "git@Git.Test:team/app.git", true},
		{"https://git.test/team/app", "https://git.test/team/App", false},
		{"https://git.test/team/app", "https://git.test:8443/team/app", false},
		{"git@git.test:team/app", "git@git.test:other/app", false},
	} {
		m, err := merge(follows(c.old), []config.MirrorRepo{{Name: "app", URL: c.new, Branches: []string{"dev"}}})
		if c.same && (err != nil || m.Repos[0].URL != c.old || len(m.Repos[0].Branches) != 2) {
			t.Errorf("%s and %s: %+v %v", c.old, c.new, m, err)
		}
		if !c.same && (err == nil || !strings.Contains(err.Error(), c.old) || !strings.Contains(err.Error(), c.new)) {
			t.Errorf("%s and %s: %v, want both URLs", c.old, c.new, err)
		}
	}
}
