package machines

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// What Kept names is never removed, so a file that cannot be read now is not started over.
func TestCopiesThatCannotBeReadAreNotReplaced(t *testing.T) {
	ownHome(t)
	r := Register{Dir: filepath.Join(t.TempDir(), Folder)}
	file := filepath.Join(r.Dir, "copies.json")
	if err := os.MkdirAll(file, 0o700); err != nil { // a folder there fails to read on every system
		t.Fatal(err)
	}
	called := false
	if err := r.KeepCopy(idA, func(*Copy) { called = true }); err == nil || called {
		t.Fatalf("it went on without knowing what it held: %v", err)
	}
}

// A damaged one is started over, and since what it kept is not known, everything set aside is.
func TestDamagedCopiesKeepWhatIsSetAside(t *testing.T) {
	ownHome(t)
	home := t.TempDir()
	r := Register{Dir: filepath.Join(home, Folder)}
	aside := filepath.Join(home, "mailbox.before-20260101-000000.000")
	for _, dir := range []string{r.Dir, aside, filepath.Join(home, "mailbox")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.Dir, "copies.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := r.KeepCopy(idA, func(c *Copy) { c.Tried = now }); err != nil {
		t.Fatal(err)
	}
	self, err := LocalID()
	if err != nil {
		t.Fatal(err)
	}
	all, err := r.Copies()
	if err != nil || !slices.Equal(all[self].Kept, []string{aside}) || !all[idA].Tried.Equal(now) {
		t.Fatalf("%+v %v", all, err)
	}
}
