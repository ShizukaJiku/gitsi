package config

import "testing"

// An item is held in memory while it travels: the cap holds whatever the file says.
func TestClipMaxBytes(t *testing.T) {
	for set, want := range map[int]int64{0: DefaultClipMaxSizeMB, -1: DefaultClipMaxSizeMB, 20: 20, 256: 256, 100000: 256} {
		if got := (Clip{MaxSizeMB: set}).MaxBytes(); got != want<<20 {
			t.Errorf("max_size_mb %d: %d bytes, want %d MiB", set, got, want)
		}
	}
}
