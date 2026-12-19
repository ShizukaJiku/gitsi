package progress

import (
	"math"
	"testing"
	"time"
)

func TestBytesUnits(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1048575: "1.0 MiB", 1048576: "1.0 MiB", 1<<30 - 1: "1.0 GiB",
		1 << 40: "1.0 TiB", 1 << 50: "1.0 PiB", math.MaxInt64: "8.0 EiB",
	} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		-2 * time.Minute: "just now", 0: "0 s ago", 59 * time.Second: "59 s ago", time.Minute: "1 min ago",
		59 * time.Minute: "59 min ago", time.Hour: "1 h ago", 47 * time.Hour: "47 h ago", 48 * time.Hour: "2 days ago",
	} {
		if got := Ago(now, now.Add(-d)); got != want {
			t.Errorf("Ago(%v) = %q, want %q", d, got, want)
		}
	}
	if got := Ago(now, time.Time{}); got != "never" {
		t.Errorf("zero time: %q", got)
	}
}

func TestShortForms(t *testing.T) {
	long := "0123456789abcdef"
	if ShortCommit(long) != long[:10] || ShortDigest(long) != long[:12] || ShortID(long) != long[:8] || ShortCommit("ab") != "ab" ||
		ShortID("") != "" || OnOff(true) != "on" || OnOff(false) != "off" {
		t.Fatal("wrong short forms")
	}
}
