package mailbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// Box is a mailbox: Inbox receives what the edge sends; Outbox keeps what the hub leaves for the edge.
type Box string

const (
	Inbox  Box = "inbox"
	Outbox Box = "outbox"
)

// Valid reports whether the box exists.
func (b Box) Valid() bool { return b == Inbox || b == Outbox }

// Kind is the content type of an item.
type Kind string

const (
	File Kind = "file"
	Dir  Kind = "dir" // tar archive of a folder
	Text Kind = "text"
)

// Valid reports whether the kind exists.
func (k Kind) Valid() bool { return k == File || k == Dir || k == Text }

// DefaultMaxSize is the per-item cap when no other is configured.
const DefaultMaxSize int64 = 4 << 30

// Item is an item's metadata.
type Item struct {
	ID      string    `json:"id"`
	Kind    Kind      `json:"kind"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
	Created time.Time `json:"created"`
	// Enc is the encoding of the stored content ("" = as is, EncGzip = compressed tar). Size and SHA256 describe the bytes that
	// travel, already encoded, so the hub verifies them without knowing about compression.
	Enc string `json:"enc,omitempty"`
	// N is the item's number in its box, given when it is stored: it does not change while the item lives and is not given again
	// after it goes, so `take 2` or `take -rm 2` reach the item a list showed even if others came or went in between.
	N int `json:"n,omitempty"`
	// From, To and TakenBy address an item of the shared mailbox (mailbox.shared on the hub): who sent it (user@machine, or Hub),
	// the machines it is for (none = every machine but the sender) and those that already took it. An item without From was left
	// by the hub.
	From    string   `json:"from,omitempty"`
	To      []string `json:"to,omitempty"`
	TakenBy []string `json:"taken_by,omitempty"`
	// Box is the box the item was listed from; it is not stored.
	Box Box `json:"-"`
	// uploader is the edge that uploads it, also when the item does not say so (From): it tells one upload from another.
	uploader string
}

// Hub is the name the hub has as sender or recipient in the shared mailbox; edges are user@machine.
const Hub = "hub"

// Sender is who sent the item: From, or the hub for an item without it.
func (it Item) Sender() string {
	if it.From == "" {
		return Hub
	}
	return it.From
}

// For reports whether the item is for machine who and who has not taken it yet: a machine never gets back what it sent.
func (it Item) For(who string) bool {
	return !SameMachine(who, it.Sender()) && (len(it.To) == 0 || among(it.To, who)) && !among(it.TakenBy, who)
}

// again is it sent once more, by from to the machines in to (none: everyone else). Whoever had not taken it yet still gets it: a
// second delivery does not cancel the first.
func (it Item) again(from string, to []string) Item {
	old := it
	it.From, it.TakenBy = from, nil
	switch {
	case len(to) == 0:
		it.To = nil
	case len(old.To) == 0: // it still is for everyone
		it.To = nil
		for _, who := range append(slices.Clone(old.TakenBy), old.Sender()) {
			if !among(to, who) && !among(it.TakenBy, who) {
				it.TakenBy = append(it.TakenBy, who)
			}
		}
	default:
		it.To = slices.Clone(to)
		for _, who := range old.To {
			if old.For(who) && !SameMachine(who, it.Sender()) && !among(it.To, who) {
				it.To = append(it.To, who)
			}
		}
		slices.Sort(it.To)
	}
	return it
}

// SameMachine compares machine names as `setup hub` does: without case (Windows names a machine in capitals or not).
func SameMachine(a, b string) bool { return strings.EqualFold(a, b) }

func among(list []string, who string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return SameMachine(x, who) })
}

// recipients is who the item is for: To, or everyone but the sender; nil when everyone is not known.
func (it Item) recipients(everyone []string) []string {
	if len(it.To) > 0 {
		return it.To
	}
	if everyone == nil {
		return nil
	}
	var out []string
	for _, who := range everyone {
		if !SameMachine(who, it.Sender()) {
			out = append(out, who)
		}
	}
	return out
}

// EncGzip marks a Dir item whose tar travels gzip-compressed.
const EncGzip = "gzip"

// Typed errors so upper layers decide the message.
var (
	ErrNotFound = errors.New("the item does not exist")
	ErrOffset   = errors.New("the offset does not match what was already received")
	ErrTooLarge = errors.New("the item exceeds the maximum allowed size")
	ErrHash     = errors.New("the content hash does not match")
	errDamaged  = errors.New("the item's metadata is damaged")
)

var (
	idRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	shaRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// NewID derives an item's id: deterministic, so an interrupted upload resumes with the same id.
func NewID(kind Kind, name, sha string) string {
	h := sha256.Sum256([]byte(string(kind) + "\x00" + name + "\x00" + sha))
	return hex.EncodeToString(h[:])[:16]
}

// Validate checks a complete item before accepting it.
func (it Item) Validate(max int64) error {
	if err := it.Check(); err != nil {
		return err
	}
	if it.Size > max {
		return fmt.Errorf("%w (%d > %d)", ErrTooLarge, it.Size, max)
	}
	return nil
}

// Check is Validate without the size limit, which only the hub knows. The edge runs it on every item the hub sends before
// it uses the item's name and id in local paths: what comes from the network is not trusted, whoever sent it.
func (it Item) Check() error {
	if !it.Kind.Valid() {
		return fmt.Errorf("invalid kind: %q", it.Kind)
	}
	if err := safe.FileName(it.Name); err != nil {
		return err
	}
	if !shaRe.MatchString(it.SHA256) {
		return errors.New("invalid sha256")
	}
	if it.Size < 0 {
		return errors.New("negative size")
	}
	if it.ID != NewID(it.Kind, it.Name, it.SHA256) {
		return errors.New("the id does not match the content")
	}
	switch it.Enc {
	case "":
	case EncGzip:
		if it.Kind != Dir {
			return fmt.Errorf("the %q encoding only applies to folders, not to %q", it.Enc, it.Kind)
		}
	default:
		return fmt.Errorf("unsupported encoding: %q", it.Enc) // rejected at the start, not after downloading everything
	}
	return nil
}
