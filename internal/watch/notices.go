package watch

// Notices posted by the hub's own operations (a debug that finished, a proxy session that ended). The operation writes one small
// file into a spool folder; each watch session of the addressed edge sends the ones that appear after it started. Nothing is
// stored beyond a few minutes and nothing travels but typed data.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// Notice types posted by hub operations.
const (
	EvDevstack       = "devstack.done"   // a devstack debug, undo or follow asked by this edge finished
	EvDevstackFailed = "devstack.failed" // ... or failed; Detail says why
	EvProxyLost      = "proxy.lost"      // the build proxy session this edge kept open ended
)

// noticeTTL is how long a posted notice waits for a session to take it.
const noticeTTL = 10 * time.Minute

// NoticeDir is the spool folder under the hub's home.
func NoticeDir(hubHome string) string {
	return filepath.Join(filepath.FromSlash(hubHome), "watch", "notices")
}

// Notice is addressed to one edge (user@machine).
type Notice struct {
	Edge   string `json:"edge"`
	Type   string `json:"type"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// PostNotice leaves a notice for the edge n.Edge. It is best effort: a notice that cannot be written is not worth failing for.
func PostNotice(dir string, n Notice) error {
	if !ValidIdentity(n.Edge) || n.Type != EvDevstack && n.Type != EvDevstackFailed && n.Type != EvProxyLost {
		return fmt.Errorf("invalid notice")
	}
	n.Name, n.Detail = fit(n.Name, maxName), fit(n.Detail, maxDetail)
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var salt [4]byte
	_, _ = rand.Read(salt[:])
	name := fmt.Sprintf("%020d-%s.json", time.Now().UnixNano(), hex.EncodeToString(salt[:]))
	if err := fsx.WriteFileAtomic(filepath.Join(dir, name), data, 0o600); err != nil {
		return err
	}
	old, _ := os.ReadDir(dir)
	for _, e := range old {
		if ns, _, _ := strings.Cut(e.Name(), "-"); ns != "" {
			if t, err := strconv.ParseInt(ns, 10, 64); err == nil && time.Since(time.Unix(0, t)) > noticeTTL {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	return nil
}

// noticesFor returns the notices for edge that are not in seen, and leaves in seen the ones there are now. It goes by name, not
// by time: of two posted at once, the one that started first can be the last to appear.
func noticesFor(dir, edge string, seen map[string]bool) []Event {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	there := map[string]bool{}
	var out []Event
	for _, e := range entries { // in name order, which is by time
		name := e.Name()
		if !strings.HasSuffix(name, ".json") { // the temporary file of one being written
			continue
		}
		there[name] = true
		if seen[name] {
			continue
		}
		data, err := fsx.ReadFileRetry(filepath.Join(dir, name))
		if err != nil {
			continue // in use: read on the next look
		}
		seen[name] = true
		var n Notice
		if json.Unmarshal(data, &n) != nil || n.Edge != edge {
			continue
		}
		out = append(out, Event{Type: n.Type, Name: n.Name, Detail: n.Detail})
	}
	maps.DeleteFunc(seen, func(name string, _ bool) bool { return !there[name] })
	return out
}
