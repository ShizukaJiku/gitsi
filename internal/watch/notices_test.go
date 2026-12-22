package watch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/proto"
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
	seen := map[string]bool{}
	got := noticesFor(dir, "me@pc", seen)
	if len(got) != 1 || got[0].Type != EvDevstack || !got[0].Valid() {
		t.Fatalf("notices for me@pc: %+v", got)
	}
	if again := noticesFor(dir, "me@pc", seen); len(again) != 0 {
		t.Fatalf("a notice is delivered once per session: %+v", again)
	}
	other := noticesFor(dir, "other@pc", map[string]bool{})
	if len(other) != 1 || strings.ContainsRune(other[0].Detail, 0x1b) {
		t.Fatalf("control characters must not travel: %+v", other)
	}
}

// The writer and the session must agree on the folder: a notice posted while the edge listens reaches it, an earlier one does not.
func TestAPostedNoticeReachesTheListeningEdge(t *testing.T) {
	w := newWorld(t)
	dir := NoticeDir(filepath.Dir(w.stateDir))
	post := func(name string) {
		t.Helper()
		if err := PostNotice(dir, Notice{Edge: "u@EDGE-1", Type: EvDevstack, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	post("shop/before")
	w.run(t)
	states := func() []string { s, _ := filepath.Glob(filepath.Join(w.stateDir, "*.json")); return s }
	waitFor(t, "the session starts", func() bool { return len(states()) > 0 })
	post("shop/api")
	waitFor(t, "the notice reaches the edge", func() bool { return strings.Contains(w.out.String(), "shop/api is deployed") })
	if strings.Contains(w.out.String(), "shop/before") {
		t.Errorf("a notice from before the session is not news:\n%s", w.out)
	}
}

// Nothing piles up: posting deletes the notices no session can still take.
func TestPostingDeletesOldNotices(t *testing.T) {
	dir := t.TempDir()
	at := func(age time.Duration) string {
		p := filepath.Join(dir, fmt.Sprintf("%020d-00.json", time.Now().Add(-age).UnixNano()))
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, recent := at(noticeTTL+time.Minute), at(noticeTTL-time.Minute)
	if err := PostNotice(dir, Notice{Edge: "me@pc", Type: EvDevstack}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old notice is still there: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("a notice that still waits was deleted: %v", err)
	}
}

// What the hub shortens must fit what the edge accepts, which counts bytes: otherwise it ignores the notice.
func TestShortenedNoticesAreValid(t *testing.T) {
	dir, long := t.TempDir(), strings.Repeat("\u2714\u00e1", 200)
	for _, name := range []string{strings.Repeat("x", 130), long} {
		if err := PostNotice(dir, Notice{Edge: "me@pc", Type: EvDevstackFailed, Name: name, Detail: long}); err != nil {
			t.Fatal(err)
		}
	}
	got := noticesFor(dir, "me@pc", map[string]bool{})
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	var wire bytes.Buffer
	s := &session{h: &Handler{}, w: &wire}
	if err := s.store(inbound{it: clip.Item{ID: clip.NewID()}, err: errors.New(long)}); err != nil {
		t.Fatal(err)
	}
	f, err := proto.ReadFrame(&wire)
	var refused Event
	if err != nil || json.Unmarshal(f.Payload, &refused) != nil {
		t.Fatalf("%+v %v", f, err)
	}
	for _, e := range append(got, refused) {
		if !e.Valid() || !utf8.ValidString(e.Name+e.Detail) || !strings.HasSuffix(e.Detail, "...") {
			t.Errorf("the edge ignores it: %+v", e)
		}
	}
}

// A session that looks while a notice is being written must still deliver it once it is complete.
func TestANoticeBeingWrittenIsNotSkipped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "00000000000000000005-ab.json")
	tmp := path + ".tmp-1" // as fsx.WriteFileAtomic names it
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	if got := noticesFor(dir, "u@EDGE-1", seen); len(got) != 0 {
		t.Fatalf("half a notice: %+v", got)
	}
	// another one, started later, is complete before
	later := filepath.Join(dir, "00000000000000000006-cd.json")
	if err := os.WriteFile(later, []byte(`{"edge":"u@EDGE-1","type":"devstack.done","name":"shop/web"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := noticesFor(dir, "u@EDGE-1", seen); len(got) != 1 || got[0].Name != "shop/web" {
		t.Fatalf("the later notice: %+v", got)
	}
	if err := os.WriteFile(tmp, []byte(`{"edge":"u@EDGE-1","type":"devstack.done","name":"shop/api"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got := noticesFor(dir, "u@EDGE-1", seen); len(got) != 1 || got[0].Name != "shop/api" {
		t.Fatalf("the complete notice was lost: %+v", got)
	}
}

// The hub's copy that is too large for the edge may have a file name of 255 bytes: the reason must still reach the edge.
func TestTheRefusalOfALargeCopyWithALongNameIsValid(t *testing.T) {
	store := &clip.Slot{Dir: t.TempDir()}
	data := []byte("content")
	if err := store.Put(clip.Item{ID: clip.NewID(), Kind: clip.KindFiles, Name: strings.Repeat("\u3042", 80), Count: 1, Size: int64(len(data)),
		SHA256: clip.Sum(data), Time: time.Now()}, data); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	s := &session{h: &Handler{Clip: store}, w: &wire, edgeID: "me@pc", req: Request{ClipMax: 1}}
	if err := s.checkClip(); err != nil {
		t.Fatal(err)
	}
	f, err := proto.ReadFrame(&wire)
	var e Event
	if err != nil || json.Unmarshal(f.Payload, &e) != nil || e.Type != EvClipRefused || !e.Valid() {
		t.Errorf("the edge ignores it: %+v %v", e, err)
	}
}
