package drop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

func (m mod) take(ctx context.Context, env *module.Env, args []string) error {
	if env.Config.Role == config.RoleHub {
		return m.hubTake(ctx, env, args)
	}
	o, err := parseTake(env, args, "outbox")
	if err != nil {
		return err
	}
	sess, err := m.open(ctx, env)
	if err != nil {
		return err
	}
	defer sess.Close()
	c := mailview.Client(sess.RW)
	c.Skipped = func(err error) { fmt.Fprintf(env.Stderr, "Warning: %v; it is left out\n", err) }

	items, err := c.List()
	if err != nil {
		return err
	}
	items, err = m.takeFrom(ctx, env, o, takeBox{name: "outbox", empty: "There is nothing in the hub's outbox.",
		fetch: func(it mailbox.Item) fetchFunc {
			return func(dir string) (string, error) { return fetchVerified(ctx, c, env, it, dir) }
		},
		del: func(it mailbox.Item) error { return c.Delete(it.ID) },
		shown: func(it mailbox.Item) {
			_ = policy.Audit(env.Config.Policy, "take", fmt.Sprintf("kind=%s name=%s size=%d id=%s show=1", it.Kind, it.Name, it.Size, it.ID))
		},
	}, items)
	if err != nil || len(items) == 0 {
		return err
	}
	if err := os.MkdirAll(o.dir, 0o755); err != nil {
		return err
	}
	cleanup.Parts(o.dir, time.Now(), false) // partial downloads abandoned more than 7 days ago (recent ones are resumed)
	failed := 0
	for _, it := range items {
		dest, err := fetchOne(ctx, c, env, it, o.dir)
		if err != nil {
			failed++
			fmt.Fprintf(env.Stderr, "%s (%s): %v\n", it.Name, progress.ShortID(it.ID), err)
			continue
		}
		_ = policy.Audit(env.Config.Policy, "take", fmt.Sprintf("kind=%s name=%s size=%d id=%s", it.Kind, it.Name, it.Size, it.ID))
		if it.Kind != mailbox.Text {
			fmt.Fprintf(env.Stdout, "Received: %s -> %s\n", it.Name, dest)
		}
		if !o.keep {
			if err := c.Delete(it.ID); err != nil {
				fmt.Fprintf(env.Stderr, "could not remove %s from the outbox: %v\n", it.Name, err)
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d item(s) were not received; they stay in the outbox", failed)
	}
	return nil
}

// maxClip caps the text or image copied as data to the clipboard (these payloads are held in memory). Files and folders have
// no limit: their path goes to the clipboard, as when copied in Explorer.
const maxClip = 64 << 20

// clipRoot is the folder where 'take -clip' leaves files and folders (injectable in tests).
func (m mod) clipRoot() (string, error) {
	if m.clipDir != "" {
		return m.clipDir, nil
	}
	return cleanup.ClipRoot()
}

// takeToClipboard copies a verified item to the clipboard. A text goes as text. A file or a folder is left in clipRoot/<id>/ and
// its path goes to the clipboard (it pastes into Explorer, an email, a chat...); an image file also goes as an image, to paste it
// into a chat or an image editor.
func (m mod) takeToClipboard(ctx context.Context, env *module.Env, it mailbox.Item, keep bool, fetch fetchFunc, del func() error) error {
	var content clipboard.Content
	var where string
	if it.Kind == mailbox.Text {
		if it.Size > maxClip {
			return fmt.Errorf("%s takes %s: too much text for the clipboard (at most %s); receive it without -clip", it.Name, human(it.Size), human(maxClip))
		}
		tmp, err := os.MkdirTemp("", "gitsi-clip-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		part, err := fetch(tmp)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(part)
		if err != nil {
			return err
		}
		content = clipboard.Content{Kind: clipboard.Text, Text: string(b)}
		if !utf8.Valid(b) { // the clipboard would change it as text: it goes as a file
			root, err := m.clipRoot()
			if err != nil {
				return err
			}
			cleanup.Clips(root, time.Now(), false)
			where = filepath.Join(root, it.ID, it.Name)
			if err := os.MkdirAll(filepath.Dir(where), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(where, b, 0o600); err != nil {
				return err
			}
			content = clipboard.Content{Files: []string{where}}
		}
	} else {
		root, err := m.clipRoot()
		if err != nil {
			return err
		}
		cleanup.Clips(root, time.Now(), false) // copies older than 7 days
		dir := filepath.Join(root, it.ID)
		// receiving the same item again replaces it, but what a cut download left is what this one resumes
		old, _ := os.ReadDir(dir)
		for _, e := range old {
			if e.Name() != partName(it) {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		dest, err := fetchAndPlace(env, it, dir, fetch)
		if err != nil {
			return err
		}
		content.Files = []string{dest}
		where = dest
		if it.Kind == mailbox.File && isImage(it.Name) && it.Size <= maxClip {
			// Windows converts the others; elsewhere the clipboard gets the file
			if b, err := os.ReadFile(dest); err == nil && (runtime.GOOS == "windows" || strings.EqualFold(filepath.Ext(it.Name), ".png")) {
				content.PNG = b
			}
		}
	}
	if err := m.toClip(ctx, content); err != nil {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "take", fmt.Sprintf("kind=%s name=%s size=%d id=%s clip=1", it.Kind, it.Name, it.Size, it.ID))
	switch {
	case where == "":
		fmt.Fprintf(env.Stdout, "Copied to the clipboard: %s (%s). Paste with Ctrl+V.\n", it.Name, human(it.Size))
	default:
		fmt.Fprintf(env.Stdout, "Copied to the clipboard: %s (%s, %s). Paste with Ctrl+V in Explorer, an email or a chat.\n  Saved in %s\n", it.Name, it.Kind, human(it.Size), where)
	}
	if !keep {
		if err := del(); err != nil {
			fmt.Fprintf(env.Stderr, "could not take %s out of the mailbox: %v\n", it.Name, err)
		}
	}
	return nil
}

// isImage reports whether the clipboard can hold the file as an image too: the formats with a decoder in the standard library.
func isImage(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif":
		return true
	}
	return false
}

// fetchFunc leaves the verified item in dir/.gitsi-<id>.part and returns that path. On the edge it downloads it from the hub
// (fetchVerified); on the hub it copies it from its own mailbox (localFetch).
type fetchFunc func(dir string) (string, error)

// fetchOne downloads (resuming a partial), verifies the hash and puts the item in place.
func fetchOne(ctx context.Context, c *mailbox.Client, env *module.Env, it mailbox.Item, dir string) (string, error) {
	return fetchAndPlace(env, it, dir, func(d string) (string, error) { return fetchVerified(ctx, c, env, it, d) })
}

// fetchAndPlace gets the verified item and leaves it in dir under its name (a folder is extracted whole).
func fetchAndPlace(env *module.Env, it mailbox.Item, dir string, fetch fetchFunc) (string, error) {
	part, err := fetch(dir)
	if err != nil {
		return "", err
	}
	r, err := os.Open(part)
	if err != nil {
		return "", err
	}
	endSave := env.Progress().Phase("Extracting " + it.Name)
	dest, err := materialize(it, r, dir, env.Stdout, mailbox.DefaultMaxSize)
	endSave()
	r.Close()
	if err != nil {
		return "", err
	}
	os.Remove(part)
	return dest, nil
}

// partName is the file a download of it goes to until it is verified, inside the folder that receives it.
func partName(it mailbox.Item) string { return ".gitsi-" + it.ID + ".part" }

// fetchVerified downloads the item to dir/.gitsi-<id>.part (resuming a partial) and verifies its hash. It returns the verified
// file's path; on a mismatch, it removes it.
func fetchVerified(ctx context.Context, c *mailbox.Client, env *module.Env, it mailbox.Item, dir string) (string, error) {
	part := filepath.Join(dir, partName(it))
	var offset int64
	if st, err := os.Stat(part); err == nil && st.Size() <= it.Size {
		offset = st.Size()
	}
	// Windows does not allow truncating a file opened with O_APPEND: from scratch it opens with O_TRUNC, when resuming with O_APPEND.
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if offset > 0 {
		flags = os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return "", err
	}
	_, gerr := c.Get(ctx, it.ID, offset, f, transfer(env, it.Name, it.Size, "verifying"))
	// Close flushes the file: its failure (a full disk) is the real cause, not the hash mismatch the verification would report
	if cerr := f.Close(); gerr == nil {
		gerr = cerr
	}
	if gerr != nil {
		return "", fmt.Errorf("%w (what was downloaded stays to resume)", gerr)
	}
	r, err := os.Open(part)
	if err != nil {
		return "", err
	}
	defer r.Close()
	endVerify := env.Progress().Phase("Verifying " + it.Name)
	verr := mailbox.Verify(it, r)
	endVerify()
	if err := verr; err != nil {
		r.Close()
		os.Remove(part)
		return "", fmt.Errorf("verification failed, the download was discarded: %w", err)
	}
	return part, nil
}

// TakeByID brings item id from the hub's outbox to dir and takes it out of the outbox, like 'gitsi take <id> -dir <dir>'. 'run
// -repo -get' uses it (it gets it as a function from app, so no module depends on another). It returns where it ended up.
func TakeByID(ctx context.Context, env *module.Env, id, dir string) (string, error) {
	return mod{open: sshOpen}.takeByID(ctx, env, id, dir)
}

func (m mod) takeByID(ctx context.Context, env *module.Env, id, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	sess, err := m.open(ctx, env)
	if err != nil {
		return "", err
	}
	defer sess.Close()
	c := mailview.Client(sess.RW)
	items, err := c.List()
	if err != nil {
		return "", err
	}
	got, err := pick(items, []string{id})
	if err != nil {
		return "", err
	}
	it := got[0]
	dest, err := fetchOne(ctx, c, env, it, dir)
	if err != nil {
		return "", err
	}
	_ = policy.Audit(env.Config.Policy, "take", fmt.Sprintf("kind=%s name=%s size=%d id=%s", it.Kind, it.Name, it.Size, it.ID))
	if err := c.Delete(it.ID); err != nil {
		fmt.Fprintf(env.Stderr, "could not remove %s from the outbox: %v\n", it.Name, err)
	}
	return dest, nil
}
