package agentexec

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

// A session's file is published once: only a port that refuses means that the session is gone, not a slow answer.
func TestLiveKeepsTheFileOfASessionThatIsSlowToAnswer(t *testing.T) {
	defer func(old func(string, string, time.Duration) (net.Conn, error)) { dial = old }(dial)
	for name, c := range map[string]struct {
		err  error
		kept int
	}{"slow": {os.ErrDeadlineExceeded, 1}, "refused": {errors.New("refused"), 0}} {
		dir := t.TempDir()
		if _, err := publish(dir, record{Session: Session{Edge: "me@laptop"}, Port: 1}); err != nil {
			t.Fatal(err)
		}
		dial = func(string, string, time.Duration) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Err: c.err}
		}
		recs, err := live(dir)
		files, _ := os.ReadDir(dir)
		if err != nil || len(recs) != 0 || len(files) != c.kept {
			t.Errorf("%s: %v %v, %d files, want %d", name, recs, err, len(files), c.kept)
		}
	}
}
