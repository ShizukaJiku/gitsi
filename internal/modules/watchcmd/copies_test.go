package watchcmd

import (
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

func TestTheSessionOfAnEdgeStartsTheCopiesThatAreDue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	started, old := 0, startCopies
	startCopies = func() { started++ }
	t.Cleanup(func() { startCopies = old })
	cfg := config.Default()
	if err := cfg.Update(func(c *config.Config) error { c.Role = config.RoleHub; return nil }); err != nil {
		t.Fatal(err)
	}
	router, _ := HubHandler(&module.Env{Config: cfg})
	beat := router.(*watch.Handler).Beat
	beat()
	if started != 0 {
		t.Fatal("this hub has no reserve")
	}
	const id = "0123456789abcdef0123456789abcdef"
	reg := machines.Of(cfg)
	if err := reg.SetReserve(machines.Machine{ID: id, Name: "bob@BOB"}, machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "bob", HostKey: "SHA256:8vbHZVfRNk2idCaeicvHIUMYoO6czo4BaVpGtrEXvFI"}); err != nil {
		t.Fatal(err)
	}
	for tried, want := range map[time.Duration]int{0: 0, -time.Hour: 1, time.Hour: 1} { // ahead of now: the clock was set back
		started = 0
		if err := reg.KeepCopy(id, func(c *machines.Copy) { c.Tried = time.Now().Add(tried) }); err != nil {
			t.Fatal(err)
		}
		if beat(); started != want {
			t.Errorf("tried %s from now: started %d, want %d", tried, started, want)
		}
	}
	release, err := machines.LockCopies(0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	started = 0
	if beat(); started != 0 {
		t.Error("another was started while one is being made")
	}
	if !beat() {
		t.Error("the session ended, and this machine is the hub")
	}
	other := config.Default() // another process saves that this machine is an edge
	if err := other.Update(func(c *config.Config) error { c.Role = config.RoleEdge; return nil }); err != nil {
		t.Fatal(err)
	}
	if beat() {
		t.Error("the session goes on, and this machine is not the hub any more")
	}
}
