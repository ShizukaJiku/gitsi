package watch

// Notices posted by the hub's own operations (a debug that finished, a proxy session that ended). The operation writes one small
// file into a spool folder; each watch session of the addressed edge sends the ones that appear after it started. Nothing is
// stored beyond a few minutes and nothing travels but typed data.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

// noticesFor returns the notices for edge posted after the given mark (nanoseconds) and the new mark.
func noticesFor(dir, edge string, mark int64) ([]Event, int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, mark
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") { // not the temporary file of one being written: it has the same time
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []Event
	for _, name := range names {
		ns, _, _ := strings.Cut(name, "-")
		at, err := strconv.ParseInt(ns, 10, 64)
		if err != nil || at <= mark {
			continue
		}
		mark = max(mark, at)
		var n Notice
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || json.Unmarshal(data, &n) != nil || n.Edge != edge {
			continue
		}
		out = append(out, Event{Type: n.Type, Name: n.Name, Detail: n.Detail})
	}
	return out, mark
}
