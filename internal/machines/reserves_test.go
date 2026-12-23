package machines

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func reserveAt(host, tunnel string) Reserve {
	return Reserve{Reserve: config.Reserve{Host: host, Port: 22, TunnelHost: tunnel}, User: "ana", HostKey: "SHA256:" + strings.Repeat("a", 43)}
}

func TestTheHubIntroducesOnlyWhatItLoggedInTo(t *testing.T) {
	r := Register{Dir: filepath.Join(t.TempDir(), Folder)}
	see(t, r, idA, "ana@WORK")
	pc := Machine{ID: idB, Name: "ana@PC", Version: "5.0.0"}
	if err := r.SetReserve(pc, reserveAt("192.0.2.1", "")); err != nil {
		t.Fatal(err)
	}
	see(t, r, idB, "ana@PC") // its next session does not take it away
	if list, err := r.Reserves(idA); err != nil || len(list) != 1 || list[0].Name != "ana@PC" || list[0].Reserve.Host != "192.0.2.1" {
		t.Fatalf("%+v %v", list, err)
	}
	if list, _ := r.Reserves(idB); len(list) != 0 {
		t.Fatalf("a machine is not introduced to itself: %+v", list)
	}
	see(t, r, idC, "ana@PC") // installed again: nobody checked this one
	if list, _ := r.Reserves(idA); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	if err := r.SetReserve(pc, reserveAt("-oProxyCommand=x", "")); err == nil {
		t.Fatal("an address that is an ssh option was accepted")
	}
}

func TestAnEdgeKeepsTheReservesAndTellsWhatChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	pc := Machine{ID: idB, Name: "ana@PC", Reserve: reserveAt("192.0.2.1", "")}
	keep := func(want string, list ...Machine) {
		t.Helper()
		news, err := KeepReserves(list)
		if err != nil || (want == "") != (len(news) == 0) || !strings.Contains(strings.Join(news, "\n"), want) {
			t.Fatalf("news %q, want %q (%v)", news, want, err)
		}
		if known, err := KnownReserves(); err != nil || len(known) != len(list) {
			t.Fatalf("kept %+v %v", known, err)
		}
	}
	keep("")
	keep("ana@PC can become the hub (ana@192.0.2.1:22, host key SHA256:", pc)
	keep("", pc)
	pc.Alias = "pc"
	keep("", pc) // only how it is called
	if known, _ := KnownReserves(); known[0].Alias != "pc" {
		t.Fatalf("%+v", known)
	}
	pc.Reserve.TunnelHost = "ssh2.example.com"
	keep("pc can become the hub, and is reached in another way now (ana@192.0.2.1:22, tunnel ssh2.example.com", pc)
	pc.Reserve.HostKey = "SHA256:" + strings.Repeat("b", 43)
	keep("ANOTHER host key", pc)

	for name, change := range map[string]func(*Machine){
		"id":       func(m *Machine) { m.ID = "../x" },
		"name":     func(m *Machine) { m.Name = "a\x1b[31m@b" },
		"alias":    func(m *Machine) { m.Alias = "a b" },
		"host":     func(m *Machine) { m.Reserve.Host = "-oProxyCommand=x" },
		"tunnel":   func(m *Machine) { m.Reserve.TunnelHost = "a & b" },
		"user":     func(m *Machine) { m.Reserve.User = "a b" },
		"port":     func(m *Machine) { m.Reserve.Port = 0 },
		"host key": func(m *Machine) { m.Reserve.HostKey = "" },
	} {
		odd := pc
		change(&odd)
		if _, err := KeepReserves([]Machine{odd}); err == nil {
			t.Errorf("an invalid %s was accepted", name)
		}
	}
	self, err := LocalID()
	if err != nil {
		t.Fatal(err)
	}
	me := pc
	me.ID = self
	if news, err := KeepReserves([]Machine{pc, me}); err != nil || len(news) != 0 {
		t.Fatalf("this machine is not a reserve of itself: %q %v", news, err)
	}
	keep("pc can no longer become the hub")
}
