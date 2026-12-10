package watch

import (
	"strings"
	"testing"
)

func TestNoticesGoToTheirEdgeOnceAndAreValidated(t *testing.T) {
	dir := t.TempDir()
	if err := PostNotice(dir, Notice{Edge: "me@pc", Type: EvDevstack, Name: "shop/api"}); err != nil {
		t.Fatal(err)
	}
	if err := PostNotice(dir, Notice{Edge: "other@pc", Type: EvDevstackFailed, Name: "shop/api", Detail: "boom\x1b[31m"}); err != nil {
		t.Fatal(err)
	}
	if err := PostNotice(dir, Notice{Edge: "../x", Type: EvDevstack}); err == nil {
		t.Fatal("an edge that is not an identity must be refused")
	}
	if err := PostNotice(dir, Notice{Edge: "me@pc", Type: EvUpdate}); err == nil {
		t.Fatal("only the devstack notice types can be posted")
	}
	got, mark := noticesFor(dir, "me@pc", 0)
	if len(got) != 1 || got[0].Type != EvDevstack || !got[0].Valid() {
		t.Fatalf("notices for me@pc: %+v", got)
	}
	if again, _ := noticesFor(dir, "me@pc", mark); len(again) != 0 {
		t.Fatalf("a notice is delivered once per session: %+v", again)
	}
	other, _ := noticesFor(dir, "other@pc", 0)
	if len(other) != 1 || strings.ContainsRune(other[0].Detail, 0x1b) {
		t.Fatalf("control characters must not travel: %+v", other)
	}
}
