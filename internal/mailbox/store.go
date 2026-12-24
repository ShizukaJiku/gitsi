// Package mailbox is the hub's mailbox store: items (file, folder, text) that travel one way per box, always on the edge's
// initiative. It is content-agnostic: it only knows name, kind, size and hash.
//
// On-disk layout:
//
//	<root>/<box>/<id>/{meta.json,data}        complete, verified item
//	<root>/<box>/.part-<id>/{meta.json,data}  upload in progress (resumable)
package mailbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// Store manages the boxes under Root.
type Store struct {
	Root    string
	MaxSize int64 // 0 = DefaultMaxSize
	Now     func() time.Time
	// Replace: sending again what is here changes whom it is for, instead of adding to who still waits for it. An edge's queue, where
	// the last send is the one that counts.
	Replace bool

	mu        sync.Mutex
	lastPrune time.Time
}

func (s *Store) max() int64 {
	if s.MaxSize > 0 {
		return s.MaxSize
	}
	return DefaultMaxSize
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s *Store) dir(b Box, id string) string { return filepath.Join(s.Root, string(b), id) }

func (s *Store) part(b Box, id string) string { return filepath.Join(s.Root, string(b), ".part-"+id) }

func checkPart(b Box, part string) error {
	id, sent, _ := strings.Cut(part, "-")
	if strings.Trim(sent, "0123456789abcdef") != "" {
		return fmt.Errorf("invalid upload: %q", part)
	}
	return checkRef(b, id)
}

func checkRef(b Box, id string) error {
	if !b.Valid() {
		return fmt.Errorf("invalid box: %q", b)
	}
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid id: %q", id)
	}
	return nil
}

func readMeta(dir string) (Item, error) {
	var it Item
	b, err := fsx.ReadFileRetry(filepath.Join(dir, "meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		return it, ErrNotFound
	}
	if err != nil {
		return it, err
	}
	if err := json.Unmarshal(b, &it); err != nil {
		return it, fmt.Errorf("%w: %v", errDamaged, err)
	}
	return it, nil
}

// complete is the item in dir, when its content is there too: a removal cut halfway may leave one without the other.
func complete(dir string) (Item, error) {
	it, err := readMeta(dir)
	if errors.Is(err, errDamaged) { // sending it again repairs it
		return it, ErrNotFound
	}
	if err != nil {
		return it, err
	}
	if st, err := os.Stat(filepath.Join(dir, "data")); err != nil || st.Size() != it.Size {
		return it, ErrNotFound
	}
	return it, nil
}

// drop removes the item in dir. The metadata goes first: without it there is no item, whatever else is still in use.
func drop(dir string) error {
	meta := filepath.Join(dir, "meta.json")
	err := os.Remove(meta)
	for i := 0; i < 50 && err != nil && !errors.Is(err, os.ErrNotExist); i++ { // Windows: another session is reading it
		time.Sleep(10 * time.Millisecond)
		err = os.Remove(meta)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.RemoveAll(dir) // what is still in use goes with the retention
	return nil
}

// Add stores a complete content locally, as is. It computes the hash while copying.
func (s *Store) Add(b Box, kind Kind, name string, r io.Reader) (Item, error) {
	return s.AddEnc(b, kind, "", name, r)
}

// AddEnc is Add with the content's encoding ("" or EncGzip): the hub stores the compressed folders it leaves with `send` this way.
func (s *Store) AddEnc(b Box, kind Kind, enc, name string, r io.Reader) (Item, error) {
	return s.AddFor(b, kind, enc, name, r, "", nil)
}

// AddFor is AddEnc for the shared mailbox: from sent it (user@machine, or Hub) for the machines in to (none = everyone else).
// Sending again what is already there is a new delivery (see Item.again).
func (s *Store) AddFor(b Box, kind Kind, enc, name string, r io.Reader, from string, to []string) (Item, error) {
	if !b.Valid() || !kind.Valid() || (enc != "" && enc != EncGzip) {
		return Item{}, errors.New("invalid box, kind or encoding")
	}
	if err := safe.FileName(name); err != nil {
		return Item{}, err
	}
	tmpDir := filepath.Join(s.Root, string(b))
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return Item{}, err
	}
	tmp, err := os.CreateTemp(tmpDir, ".add-*")
	if err != nil {
		return Item{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, s.max()+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Item{}, err
	}
	if n > s.max() {
		return Item{}, ErrTooLarge
	}
	sha := hex.EncodeToString(h.Sum(nil))
	it := Item{ID: NewID(kind, name, sha), Kind: kind, Name: name, Size: n, SHA256: sha, Enc: enc, Created: s.now(), From: from, To: to}
	if from == Hub {
		it.From = "" // an item without From is the hub's, as the ones older versions left
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.lock()
	if err != nil {
		return Item{}, err
	}
	defer release()
	if old, err := s.readdress(b, it.ID, it.From, it.To); !errors.Is(err, ErrNotFound) {
		return old, err
	}
	dir := s.dir(b, it.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Item{}, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, "data")); err != nil {
		return Item{}, err
	}
	if it.N, err = s.bump(); err != nil {
		return Item{}, err
	}
	mb, _ := json.Marshal(it)
	if err := fsx.WriteFileAtomic(filepath.Join(dir, "meta.json"), mb, 0o600); err != nil {
		return Item{}, err
	}
	return it, nil
}

// List returns the complete items of a box, oldest first.
func (s *Store) List(b Box) ([]Item, error) {
	if !b.Valid() {
		return nil, fmt.Errorf("invalid box: %q", b)
	}
	ents, err := os.ReadDir(filepath.Join(s.Root, string(b)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, e := range ents {
		if !e.IsDir() || !idRe.MatchString(e.Name()) {
			continue // skips partials and temporaries
		}
		if it, err := readMeta(filepath.Join(s.Root, string(b), e.Name())); err == nil {
			it.Box = b
			it.ID = e.Name() // the folder is what Remove and Open use: a damaged meta.json cannot rename its item
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	if slices.ContainsFunc(out, func(it Item) bool { return it.N == 0 }) {
		if err := s.numberOld(b, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// seqWait is how long numbering an item waits for another session that is numbering one: each edge's session is a process of
// its own, so the counter is shared through a lock between processes.
const seqWait = 10 * time.Second

// lock is the lock between the hub's sessions (each edge's session is a process of its own) for whatever changes an item's
// metadata or its number.
func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return nil, err
	}
	return fsx.Lock(filepath.Join(s.Root, ".seq.lock"), seqWait)
}

// MakeRoom keeps the numbers of moved, items of another hub about to be put here with theirs, for them: it never gives those
// numbers, and an item of this hub that has one gets a new number.
func (s *Store) MakeRoom(moved []Item) error {
	var own []Item
	for _, b := range []Box{Inbox, Outbox} {
		items, err := s.List(b)
		if err != nil {
			return err
		}
		own = append(own, items...)
	}
	release, err := s.lock()
	if err != nil {
		return fmt.Errorf("number the items: %w", err)
	}
	defer release()
	highest, err := s.last()
	if err != nil {
		return err
	}
	taken := map[int]bool{}
	for _, it := range moved {
		highest, taken[it.N] = max(highest, it.N), true
	}
	if err := s.setLast(highest); err != nil {
		return err
	}
	for _, it := range own {
		if !taken[it.N] || slices.ContainsFunc(moved, func(m Item) bool { return m.Box == it.Box && m.ID == it.ID }) {
			continue // the second: the moved one replaces it
		}
		dir := s.dir(it.Box, it.ID)
		now, err := readMeta(dir)
		if err != nil {
			continue // it went meanwhile
		}
		if now.N, err = s.bump(); err != nil {
			return err
		}
		mb, _ := json.Marshal(now)
		if err := fsx.WriteFileAtomic(filepath.Join(dir, "meta.json"), mb, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// bump takes the next number from <root>/.seq, which only grows: a number is never given twice, in either box, so the hub can list
// its inbox together with what the shared mailbox has for it. The caller holds the lock.
func (s *Store) bump() (int, error) {
	n, err := s.last()
	if err != nil {
		return 0, err
	}
	return n + 1, s.setLast(n + 1)
}

// last is the last number given; 0 when none was.
func (s *Store) last() (int, error) {
	data, err := os.ReadFile(filepath.Join(s.Root, ".seq"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return n, nil
}

func (s *Store) setLast(n int) error {
	return fsx.WriteFileAtomic(filepath.Join(s.Root, ".seq"), []byte(strconv.Itoa(n)+"\n"), 0o600)
}

// readdress delivers again an item that is already here, and its retention, which counts from Created, starts over. ErrNotFound: its
// content has to be sent. The caller holds s.mu and the lock.
func (s *Store) readdress(b Box, id, from string, to []string) (Item, error) {
	it, err := complete(s.dir(b, id))
	if err != nil {
		return Item{}, err
	}
	if s.Replace {
		it.From, it.To, it.TakenBy = from, to, nil
	} else {
		it = it.again(from, to)
	}
	it.Created = s.now()
	mb, _ := json.Marshal(it)
	return it, fsx.WriteFileAtomic(filepath.Join(s.dir(b, id), "meta.json"), mb, 0o600)
}

// Taken marks item id of box b as taken by machine who. When every machine it is for took it (everyone lists the machines that
// share the mailbox; nil when not known), it goes, and Taken reports it. Taking again is harmless.
func (s *Store) Taken(b Box, id, who string, everyone []string) (gone bool, err error) {
	if err := checkRef(b, id); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.lock()
	if err != nil {
		return false, err
	}
	defer release()
	dir := s.dir(b, id)
	it, err := readMeta(dir)
	if err != nil {
		return false, err
	}
	if !among(it.TakenBy, who) {
		it.TakenBy = append(it.TakenBy, who)
	}
	recipients := it.recipients(everyone)
	if recipients != nil && !slices.ContainsFunc(recipients, func(r string) bool { return !among(it.TakenBy, r) }) {
		return true, drop(dir)
	}
	mb, _ := json.Marshal(it)
	return false, fsx.WriteFileAtomic(filepath.Join(dir, "meta.json"), mb, 0o600)
}

// numberOld gives a number to the items a version without numbers stored, oldest first, and saves it in their metadata. Another
// session may be doing the same: under the lock each one is read again, so an item is numbered once.
func (s *Store) numberOld(b Box, items []Item) error {
	release, err := s.lock()
	if err != nil {
		return fmt.Errorf("number the items: %w", err)
	}
	defer release()
	for i, it := range items {
		if it.N != 0 {
			continue
		}
		dir := s.dir(b, it.ID)
		now, err := readMeta(dir)
		if err != nil {
			continue // it went meanwhile
		}
		if now.N == 0 {
			if now.N, err = s.bump(); err != nil {
				return err
			}
			mb, _ := json.Marshal(now)
			if err := fsx.WriteFileAtomic(filepath.Join(dir, "meta.json"), mb, 0o600); err != nil {
				return err
			}
		}
		items[i].N = now.N
	}
	return nil
}

// Find resolves a full id or a unique prefix.
func (s *Store) Find(b Box, idOrPrefix string) (Item, error) {
	items, err := s.List(b)
	if err != nil {
		return Item{}, err
	}
	var hit []Item
	for _, it := range items {
		if it.ID == idOrPrefix {
			return it, nil
		}
		if idOrPrefix != "" && strings.HasPrefix(it.ID, idOrPrefix) {
			hit = append(hit, it)
		}
	}
	switch len(hit) {
	case 0:
		return Item{}, ErrNotFound
	case 1:
		return hit[0], nil
	}
	return Item{}, fmt.Errorf("the prefix %q is ambiguous (%d items)", idOrPrefix, len(hit))
}

// Open opens a complete item's content.
func (s *Store) Open(b Box, id string) (*os.File, Item, error) {
	if err := checkRef(b, id); err != nil {
		return nil, Item{}, err
	}
	it, err := readMeta(s.dir(b, id))
	if err != nil {
		return nil, Item{}, err
	}
	f, err := os.Open(filepath.Join(s.dir(b, id), "data"))
	return f, it, err
}

// Remove deletes an item (complete or partial).
func (s *Store) Remove(b Box, id string) error {
	if err := checkRef(b, id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	if _, err := readMeta(s.dir(b, id)); err != nil {
		return err
	}
	return drop(s.dir(b, id))
}
