package machinescmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

const idA, idB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// hubEnv is a hub in its own home folder, called ana@TOWER.
func hubEnv(t *testing.T) (*module.Env, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"USERPROFILE": home, "HOME": home, "COMPUTERNAME": "TOWER", "USERNAME": "ana"} {
		t.Setenv(k, v)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	var out bytes.Buffer
	return &module.Env{Stdout: &out, Stderr: &out, Config: cfg}, &out
}

func heartbeat(t *testing.T, cfg *config.Config, user, edge string, ago time.Duration) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(machines.Of(cfg).Dir), "watch")
	os.MkdirAll(dir, 0o700)
	b, _ := json.Marshal(watch.EdgeState{Edge: edge, User: user, Version: "4.2.0", Connected: true, LastPing: time.Now().Add(-ago)})
	if err := os.WriteFile(filepath.Join(dir, user+"@"+edge+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func callOp(t *testing.T, env *module.Env, op string, req request) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(req)
	res, err := module.IndexHubOps(mod{}.HubOps())[op].Run(context.Background(), env, raw, nil)
	b, _ := json.Marshal(res)
	return string(b), err
}

func TestMachinesListsTheHubFirstAndWhoListens(t *testing.T) {
	env, out := hubEnv(t)
	reg := machines.Of(env.Config)
	for _, m := range []machines.Machine{{ID: idA, Name: "a.perez@OFFICE", Version: "5.0.0"}, {ID: idB, Name: "ana@LAPTOP", Version: "5.0.0"}} {
		if err := reg.See(machines.Machine{ID: m.ID, Name: strings.Replace(m.Name, "a.perez", "old", 1)}); err != nil {
			t.Fatal(err)
		}
		if err := reg.See(m); err != nil {
			t.Fatal(err)
		}
	}
	heartbeat(t, env.Config, "a.perez", "OFFICE", time.Second)
	heartbeat(t, env.Config, "old", "OFFICE", 72*time.Hour) // the file of the name it had
	heartbeat(t, env.Config, "bea", "OLDBOX", time.Second)  // an edge without identity
	if err := machinesCmd(context.Background(), env, []string{"rename", "a.perez@OFFICE", "corp"}); err != nil || !strings.Contains(out.String(), "a.perez@OFFICE is now corp") {
		t.Fatalf("%v %s", err, out)
	}
	env.JSON = true
	out.Reset()
	var got []row
	if err := machinesCmd(context.Background(), env, nil); err != nil || json.Unmarshal(out.Bytes(), &got) != nil {
		t.Fatalf("%v %s", err, out)
	}
	var lines []string
	for _, r := range got {
		lines = append(lines, strings.Join([]string{r.Alias, r.Role, r.Name, r.State}, "|"))
	}
	want := "|hub|ana@TOWER|\ncorp|edge|a.perez@OFFICE|listening\n|edge|ana@LAPTOP|disconnected\n|edge|bea@OLDBOX|listening"
	if strings.Join(lines, "\n") != want {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), want)
	}
	env.JSON = false
	out.Reset()
	if err := machinesCmd(context.Background(), env, nil); err != nil || strings.Count(out.String(), "(this machine)") != 1 || !strings.Contains(out.String(), "Give one an alias") {
		t.Fatalf("%v %s", err, out)
	}
	if err := machinesCmd(context.Background(), env, []string{"rename", "corp"}); err == nil {
		t.Fatal("rename needs a machine and an alias")
	}
}

// Asking registers who asks, so an edge can be given an alias without having opened watch.
func TestAnEdgeRegistersWhenItAsks(t *testing.T) {
	env, _ := hubEnv(t)
	me := machines.Machine{ID: idA, Name: "ana@LAPTOP", Version: "5.0.0"}
	if got, err := callOp(t, env, "machines.list", request{Me: me}); err != nil || !strings.Contains(got, "ana@LAPTOP") || !strings.Contains(got, "ana@TOWER") {
		t.Fatalf("%s %v", got, err)
	}
	if got, err := callOp(t, env, "machines.rename", request{Me: me, Who: "ana@TOWER", Alias: "tower"}); err != nil || !strings.Contains(got, `"alias":"tower"`) {
		t.Fatalf("%s %v", got, err)
	}
	me.ID = "../x"
	if _, err := callOp(t, env, "machines.list", request{Me: me}); err == nil {
		t.Fatal("an invalid identity was accepted")
	}
}

// Without watch, `gitsi machines` is what tells an edge which machines may become the hub.
func TestAnEdgeKeepsTheReservesItLists(t *testing.T) {
	env, out := hubEnv(t)
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "ana", HostKey: "SHA256:" + strings.Repeat("a", 43)}
	pc := row{Machine: machines.Machine{ID: idA, Alias: "pc", Name: "ana@PC", Reserve: how}, Role: roleEdge}
	hub := row{Machine: machines.Machine{ID: idB, Name: "ana@OLD", Reserve: how}, Role: roleHub}
	keepReserves(env, []row{hub, pc})
	known, err := machines.KnownReserves()
	if err != nil || len(known) != 1 || known[0].ID != idA || !strings.Contains(out.String(), "pc can become the hub (") {
		t.Fatalf("%+v %v %s", known, err, out)
	}
}
