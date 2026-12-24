package clip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"io/fs"
)

// Sharer turns clipboard copies into items and received items into clipboard content, on the hub and on the edge alike. Only how
// an item is sent differs (the hub stores it in its slot, the edge sends it in its watch session), and that is injected.
type Sharer struct {
	Read  clipboard.Reader
	Write clipboard.Writer
	// Seq returns the clipboard's change counter (GetClipboardSequenceNumber). It tells this process's own writes apart from the
	// user's copies. nil: echo suppression relies on the content only.
	Seq func() uint32
	// Private reports whether what is copied is marked as not to be monitored (password managers). nil: never.
	Private func() bool
	// Allowed reports whether the clipboard may still be shared: the policy can be turned off while this runs. nil: always.
	Allowed   func() bool
	MaxSize   int64
	FilesRoot string // where received files and images are left to paste (%LOCALAPPDATA%\gitsi\clipboard)
	Send      func(ctx context.Context, it Item, data []byte) error
	Log       func(format string, a ...any) // one line in watch's output
	Notify    func(title, message string)   // a tray notification; nil: none
	Audit     func(action, detail string)
	Debounce  time.Duration // auto mode: wait this long after the last change before reading (300 ms)
	Now       func() time.Time

	sending sync.Mutex // one copy is sent at a time (the hotkey and auto mode may fire together); taken before busy
	busy    sync.Mutex // one use of the clipboard at a time; never held while waiting for the other machine

	mu      sync.Mutex
	auto    bool
	ownSeq  uint32 // change counter right after this process wrote the clipboard
	haveOwn bool
	lastIn  Item // last item written to the clipboard
	lastOut Item // last item sent
	timer   *time.Timer
	toldOff bool // under busy: the refusal is logged once each time the policy goes off
}

// off reports, under busy, whether sharing was turned off meanwhile.
func (s *Sharer) off() bool {
	if s.Allowed == nil || s.Allowed() {
		s.toldOff = false
		return false
	}
	if !s.toldOff {
		s.toldOff = true
		s.logf("the clipboard policy is off: nothing is sent or received (to share again: gitsi policy set clip on)")
	}
	return true
}

// repeatWindow is how long auto mode takes the same content as the copy it already sent. Screenshot tools write the clipboard
// again about a second after the first time (they add formats to the same image), past the debounce: without it the other machine
// received each screenshot twice. Later, the same content is a new copy and goes (the other side may have copied something else).
const repeatWindow = 5 * time.Second

// SetAuto turns auto mode on or off (every copy is sent, not only on the hotkey).
func (s *Sharer) SetAuto(on bool) {
	s.mu.Lock()
	s.auto = on
	s.mu.Unlock()
}

// Auto reports whether auto mode is on.
func (s *Sharer) Auto() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auto
}

// Changed is called on every clipboard change. In auto mode it sends the copy once the clipboard has been quiet for Debounce:
// some programs write the clipboard in several steps, and only the last one counts.
func (s *Sharer) Changed(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.auto {
		return
	}
	d := s.Debounce
	if d <= 0 {
		d = 300 * time.Millisecond
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(d, func() {
		if ctx.Err() == nil {
			_ = s.Share(ctx, true)
		}
	})
}

// Share reads the clipboard and sends it. auto is true when it comes from a change in auto mode: then this process's own writes,
// what it just received and what is marked as private are not sent. The hotkey (auto false) is an explicit act and sends what is
// there.
func (s *Sharer) Share(ctx context.Context, auto bool) error {
	s.sending.Lock()
	defer s.sending.Unlock()
	// Send waits for the hub's answer, read by the same session that calls Receive: with busy held, both would wait for each other.
	s.busy.Lock()
	it, data, err := s.outgoing(ctx, auto)
	received := s.last()
	s.busy.Unlock()
	if err != nil || it.ID == "" {
		return err
	}
	if err := s.Send(ctx, it, data); err != nil {
		s.fail("could not send "+it.Describe(), err)
		return err
	}
	s.mu.Lock()
	s.lastOut = it
	if s.lastIn.ID == received.ID { // unless another item arrived meanwhile
		s.lastIn.SHA256 = "" // the other side no longer holds what it sent: copying that text again is a new copy
	}
	s.mu.Unlock()
	s.logf("sent %s", it.Describe())
	s.audit("clip.send", it)
	return nil
}

// outgoing reads the clipboard, under busy, and returns the item to send; one without an ID when there is nothing to send.
func (s *Sharer) outgoing(ctx context.Context, auto bool) (none Item, _ []byte, _ error) {
	if s.off() {
		return none, nil, nil
	}
	if auto && s.ownWrite() {
		return none, nil, nil
	}
	marked := func() bool { return s.Private != nil && s.Private() }
	private := marked()
	var c clipboard.Content
	var err error
	if !auto || !private {
		c, err = s.Read(ctx)
		private = marked() || private // a password copied while it was read
	}
	if auto && private {
		s.logf("not sent: the copy is marked as private (a password manager)")
		return none, nil, nil
	}
	if errors.Is(err, clipboard.ErrEmpty) {
		if !auto {
			s.logf("nothing to send: the clipboard holds no text, image or files")
		}
		return none, nil, nil
	}
	if err != nil {
		s.fail("could not read the clipboard", err)
		return none, nil, err
	}
	if auto && s.isEcho(c) {
		return none, nil, nil
	}
	it, data, err := s.encode(c)
	if err != nil {
		s.fail("not sent", err)
		return none, nil, err
	}
	it.Private = private // the mark travels: the other machine keeps it private too
	if auto && it.Kind == KindText && it.SHA256 == s.last().SHA256 {
		return none, nil, nil // the text just received, copied again (e.g. from the clipboard history)
	}
	if auto && s.justSent(it) {
		return none, nil, nil // the same copy written again by the program that made it
	}
	return it, data, nil
}

// Receive writes a received item to the clipboard.
func (s *Sharer) Receive(ctx context.Context, it Item, data []byte) error {
	s.busy.Lock()
	defer s.busy.Unlock()
	if s.off() {
		return nil
	}
	if int64(len(data)) != it.Size || Sum(data) != it.SHA256 {
		err := errors.New("its content does not match its SHA256")
		s.fail("discarded a clipboard item", err)
		return err
	}
	c, err := s.decode(it, data)
	if err != nil {
		s.fail("could not receive "+it.Describe(), err)
		return err
	}
	if err := s.Write(ctx, c); err != nil {
		s.fail("could not write the clipboard", err)
		return err
	}
	s.mu.Lock()
	s.lastIn = it
	if s.Seq != nil {
		s.ownSeq, s.haveOwn = s.Seq(), true
	}
	s.mu.Unlock()
	from := it.Origin
	if from == "" {
		from = "the other machine"
	}
	s.logf("received %s from %s: paste it with Ctrl+V", it.Describe(), from)
	s.audit("clip.receive", it)
	return nil
}

// justSent reports whether it has the content of the item sent last, within repeatWindow.
func (s *Sharer) justSent(it Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastOut.SHA256 == it.SHA256 && it.Time.Sub(s.lastOut.Time) < repeatWindow
}

func (s *Sharer) last() Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastIn
}

// ownWrite reports whether the clipboard still holds what this process wrote: the change that woke auto mode was its own.
func (s *Sharer) ownWrite() bool {
	if s.Seq == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.haveOwn && s.Seq() == s.ownSeq
}

// isEcho reports whether c is what this process just put on the clipboard, read back: files (and images, which are also written as
// a file) under the received item's folder.
func (s *Sharer) isEcho(c clipboard.Content) bool {
	last := s.last()
	if last.ID == "" || c.Kind != clipboard.Files || s.FilesRoot == "" {
		return false
	}
	dir := strings.ToLower(filepath.Join(s.FilesRoot, last.ID)) + string(filepath.Separator)
	for _, f := range c.Files {
		if !strings.HasPrefix(strings.ToLower(filepath.Clean(f)), dir) {
			return false
		}
	}
	return true
}

// encode turns clipboard content into an item, within MaxSize.
func (s *Sharer) encode(c clipboard.Content) (Item, []byte, error) {
	it := Item{ID: NewID(), Time: s.now()}
	var data []byte
	switch c.Kind {
	case clipboard.Text:
		it.Kind, data = KindText, []byte(c.Text)
	case clipboard.Image:
		it.Kind, it.Name, data = KindImage, "image.png", c.PNG
	case clipboard.Files:
		if _, err := archive.TreeSize(c.Files, s.MaxSize); errors.Is(err, archive.ErrTooLarge) {
			return Item{}, nil, fmt.Errorf("the copied files take more than %s (clip.max_size_mb)", progress.Bytes(s.MaxSize))
		} else if err != nil {
			return Item{}, nil, err
		}
		var buf bytes.Buffer
		if _, err := archive.PackPaths(c.Files, &buf, archive.Options{Gzip: true}); err != nil {
			return Item{}, nil, err
		}
		it.Kind, it.Name, it.Count, data = KindFiles, filepath.Base(c.Files[0]), len(c.Files), buf.Bytes()
	default:
		return Item{}, nil, clipboard.ErrEmpty
	}
	if int64(len(data)) > s.MaxSize {
		return Item{}, nil, fmt.Errorf("the %s takes %s, more than %s (clip.max_size_mb)", it.Kind, progress.Bytes(int64(len(data))), progress.Bytes(s.MaxSize))
	}
	it.Size, it.SHA256 = int64(len(data)), Sum(data)
	return it, data, nil
}

// decode turns a received item into clipboard content. Files and images are left in FilesRoot/<id> (D19 deletes them after 7
// days): files paste in Explorer, an image pastes both as an image and as a file.
func (s *Sharer) decode(it Item, data []byte) (clipboard.Content, error) {
	c, err := s.decodeContent(it, data)
	c.Private = it.Private
	return c, err
}

func (s *Sharer) decodeContent(it Item, data []byte) (clipboard.Content, error) {
	switch it.Kind {
	case KindText:
		return clipboard.Content{Kind: clipboard.Text, Text: string(data)}, nil
	case KindImage:
		dir, err := s.itemDir(it)
		if err != nil {
			return clipboard.Content{}, err
		}
		p := filepath.Join(dir, "image.png")
		if err := os.WriteFile(p, data, itemMode(it, 0o644)); err != nil {
			return clipboard.Content{}, err
		}
		return clipboard.Content{Kind: clipboard.Image, PNG: data, Files: []string{p}}, nil
	case KindFiles:
		dir, err := s.itemDir(it)
		if err != nil {
			return clipboard.Content{}, err
		}
		// The limit applies to what is extracted, not to what traveled compressed: it guards against bombs.
		if err := archive.UnpackGzip(bytes.NewReader(data), dir, 16*max(s.MaxSize, 1<<20)); err != nil {
			_ = os.RemoveAll(dir)
			return clipboard.Content{}, err
		}
		if it.Private {
			if err := ownerOnly(dir); err != nil {
				_ = os.RemoveAll(dir)
				return clipboard.Content{}, err
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) == 0 {
			return clipboard.Content{}, errors.New("the received files are empty")
		}
		var files []string
		for _, e := range entries {
			files = append(files, filepath.Join(dir, e.Name()))
		}
		sort.Strings(files)
		return clipboard.Content{Kind: clipboard.Files, Files: files}, nil
	}
	return clipboard.Content{}, fmt.Errorf("unknown kind %q", it.Kind)
}

func (s *Sharer) itemDir(it Item) (string, error) {
	if s.FilesRoot == "" {
		return "", errors.New("there is no folder to leave received files in")
	}
	if !idRe.MatchString(it.ID) {
		return "", fmt.Errorf("invalid item id %q", it.ID)
	}
	dir := filepath.Join(s.FilesRoot, it.ID)
	if err := os.MkdirAll(dir, itemMode(it, 0o755)); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Sharer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sharer) logf(format string, a ...any) {
	if s.Log != nil {
		s.Log(format, a...)
	}
}

// fail reports a problem in the output and, since the user may not be looking at it (tray), as a notification.
func (s *Sharer) fail(what string, err error) {
	s.logf("%s: %v", what, err)
	if s.Notify != nil {
		s.Notify("gitsi: clipboard", what+": "+err.Error())
	}
}

func (s *Sharer) audit(action string, it Item) {
	if s.Audit != nil {
		s.Audit(action, fmt.Sprintf("kind=%s size=%d sha256=%s id=%s origin=%s", it.Kind, it.Size, it.SHA256, it.ID, it.Origin))
	}
}

// itemMode is the mode of what a received item leaves on disk: a private one (a password manager's mark) is its owner's alone.
func itemMode(it Item, mode fs.FileMode) fs.FileMode {
	if it.Private {
		return mode & 0o700
	}
	return mode
}

// ownerOnly takes away the group's and others' access to everything under dir.
func ownerOnly(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(p, info.Mode().Perm()&0o700)
	})
}
