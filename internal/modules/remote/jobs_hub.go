package remote

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
)

const maxCommandLen = 6000 // the command travels inside ssh's command line

var jobIDRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

func newJobID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// encodePS encodes a script for `powershell -EncodedCommand` (UTF-16LE in base64).
func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// exeName takes the command's first token, reduced to harmless characters, to show it in `job ls`.
func exeName(command string) string {
	f := strings.Fields(command)
	if len(f) == 0 {
		return "?"
	}
	var b strings.Builder
	for _, r := range f[0] {
		if r < 128 && (r == '.' || r == '_' || r == '-' || r == ':' || r == '/' || r == '\\' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "?"
	}
	return b.String()
}

// Job is one row of `job ls`.
type Job struct {
	ID      string `json:"id"`
	State   string `json:"state"` // running | exited | lost
	Exit    string `json:"exit"`
	Started string `json:"started"`
	Exe     string `json:"exe"`
	Cwd     string `json:"cwd,omitempty"` // hub folder where it runs (empty: the session's starting folder)
}

// startOf is a job's start time; one without readable meta goes first.
func startOf(j Job) time.Time {
	t, _ := time.Parse(time.RFC3339, j.Started)
	return t
}

// logChunk is the result of a logs query.
type logChunk struct {
	State  string `json:"state"`
	Exit   string `json:"exit"`
	Offset int64  `json:"offset"`
	Data   []byte `json:"data,omitempty"`
	NoJob  bool   `json:"no_job,omitempty"`
}
