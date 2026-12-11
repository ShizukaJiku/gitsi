package devstackcmd

import (
	"strings"
	"testing"
)

func TestColumnsAlignAllButTheLast(t *testing.T) {
	got := columns([][]string{
		{"gateway", "started", "selected"},
		{"arsbkhomev2", "dev@abc123", "required by login +2"},
		{"redis", "started", ""}, // empty last cell: no trailing spaces
	})
	want := []string{
		"gateway      started     selected",
		"arsbkhomev2  dev@abc123  required by login +2",
		"redis        started",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("columns misaligned:\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAndMoreTruncatesWithPlusN(t *testing.T) {
	cases := []struct {
		items []string
		keep  int
		want  string
	}{
		{nil, 3, ""},
		{[]string{"a"}, 1, "a"},
		{[]string{"a", "b", "c"}, 1, "a +2"},
		{[]string{"a", "b", "c", "d"}, 3, "a, b, c +1"},
		{[]string{"a", "b"}, 0, "a, b"}, // keep <= 0 keeps all
	}
	for _, c := range cases {
		if got := andMore(c.items, c.keep); got != c.want {
			t.Errorf("andMore(%v, %d) = %q, want %q", c.items, c.keep, got, c.want)
		}
	}
}
