package remote

import (
	"bytes"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// The number a person read in job ls is that job, although the hub deleted an older one since.
func TestAJobNumberIsTheOneOfTheLastList(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	env := &module.Env{Config: &config.Config{Hub: config.Hub{Host: "192.0.2.1", User: "ana"}}, Stderr: &bytes.Buffer{}}
	numberJobs(env, []Job{{ID: "0000000a"}, {ID: "0000000b"}, {ID: "0000000c"}})
	if id, err := resolveJob(t.Context(), env, "2"); err != nil || id != "0000000b" {
		t.Fatal(id, err)
	}
	if id, err := resolveJob(t.Context(), env, "4"); err == nil {
		t.Fatal("not in the list", id)
	}
	env.Config.Hub.Host = "192.0.2.9"
	if id, err := resolveJob(t.Context(), env, "2"); err == nil {
		t.Fatal("the list of another hub", id)
	}
	env.Config.Hub.Addresses = []string{"192.0.2.9", "192.0.2.1"}
	numberJobs(env, []Job{{ID: "0000000a"}, {ID: "0000000b"}})
	env.Config.Hub.Host = "192.0.2.1" // the same hub on another of its addresses
	if id, err := resolveJob(t.Context(), env, "2"); err != nil || id != "0000000b" {
		t.Fatal(id, err)
	}
}
