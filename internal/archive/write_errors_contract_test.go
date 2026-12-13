package archive

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type rejectingArchiveWriter struct{ err error }

func (w rejectingArchiveWriter) Write([]byte) (int, error) { return 0, w.err }

func TestPackPropagatesArchiveWriterFailures(t *testing.T) {
	src := t.TempDir()
	content := filepath.Join(src, "payload.txt")
	if err := os.WriteFile(content, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("destination is closed")

	tests := []struct {
		name string
		pack func() error
	}{
		{
			name: "directory pack",
			pack: func() error {
				_, err := PackWith(src, rejectingArchiveWriter{wantErr}, Options{})
				return err
			},
		},
		{
			name: "selected paths pack",
			pack: func() error {
				_, err := PackPaths([]string{content}, rejectingArchiveWriter{wantErr}, Options{})
				return err
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.pack(); !errors.Is(err, wantErr) {
				t.Fatalf("pack error = %v, want %v", err, wantErr)
			}
		})
	}
}
