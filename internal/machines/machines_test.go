package machines

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const idA, idB, idC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccc"

func see(t *testing.T, r Register, id, name string) {
	t.Helper()
	if err := r.See(Machine{ID: id, Name: name, Version: "5.0.0"}); err != nil {
		t.Fatal(err)
	}
}

func TestAnAliasFollowsItsMachine(t *testing.T) {
	r := Register{Dir: filepath.Join(t.TempDir(), Folder)}
	see(t, r, idA, "ana@WORK")
	see(t, r, idB, "ana@LAPTOP")
	if m, err := r.Rename("ana@work", "corp"); err != nil || m.Alias != "corp" || m.ID != idA {
		t.Fatalf("%+v %v", m, err)
	}
	see(t, r, idA, "a.perez@WORK") // Windows gave the user another name
	for _, who := range []string{"corp", "CORP", "a.perez@WORK", "ana@WORK", idA} {
		if got := r.Name(who); got != "a.perez@WORK" {
			t.Errorf("%s -> %s", who, got)
		}
	}
	see(t, r, idC, "a.perez@WORK") // installed again: another identity, the same machine
	list, err := r.List()
	if m, ok := Find(list, "corp"); err != nil || !ok || m.ID != idC || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	if got := r.Name("nobody"); got != "nobody" {
		t.Fatalf("an unknown name must stay as it is: %s", got)
	}
}

func TestAnAliasIsUniqueAndValid(t *testing.T) {
	r := Register{Dir: t.TempDir()}
	see(t, r, idA, "ana@WORK")
	see(t, r, idB, "ana@LAPTOP")
	if _, err := r.Rename("ana@WORK", "corp"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"ana@LAPTOP", "Corp"}, {"ana@LAPTOP", "hub"}, {"ana@LAPTOP", "-x"}, {"ana@LAPTOP", "a b"},
		{"ana@LAPTOP", ""}, {"ana@LAPTOP", "a@b"}, {"nobody", "x"}} {
		if _, err := r.Rename(bad[0], bad[1]); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if m, err := r.Rename("corp", "Corp"); err != nil || m.Alias != "Corp" { // its own alias, spelled another way
		t.Fatalf("%+v %v", m, err)
	}
	for _, bad := range []Machine{{ID: "short", Name: "a@b"}, {ID: idC, Name: "noat"}, {ID: idC, Name: "a@b", Version: strings.Repeat("9", 81)}} {
		if r.See(bad) == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

func TestLocalIDIsCreatedOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() { ids[i], _ = LocalID() })
	}
	wg.Wait()
	b, err := os.ReadFile(filepath.Join(home, ".gitsi", "machine-id"))
	for _, id := range ids {
		if err != nil || !idRe.MatchString(id) || id != strings.TrimSpace(string(b)) {
			t.Fatalf("%q in %v, file %q %v", id, ids, b, err)
		}
	}
}

func TestADamagedRegisterIsReportedNotReplaced(t *testing.T) {
	r := Register{Dir: t.TempDir()}
	os.WriteFile(r.file(), []byte("{broken"), 0o600)
	if r.See(Machine{ID: idA, Name: "a@b"}) == nil {
		t.Fatal("it must not write over a register it cannot read")
	}
	if b, _ := os.ReadFile(r.file()); string(b) != "{broken" {
		t.Fatalf("%s", b)
	}
}
