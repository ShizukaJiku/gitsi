package hubclient

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type diagStream struct {
	transport.Stream
	stderr string
}

func (diagStream) Close() error        { return nil }
func (s diagStream) Stderr() string    { return s.stderr }
func (diagStream) Fault() *fault.Error { return nil }

func TestDiagnosisShowsTheLast300BytesOfStderr(t *testing.T) {
	for n, want := range map[int]int{300: 300, 301: 303} { // a cut tail starts with "..."
		if _, got := closeAndDiagnose(diagStream{stderr: strings.Repeat("e", n)}); len(got) != want {
			t.Errorf("%d bytes: %d shown, want %d", n, len(got), want)
		}
	}
}
