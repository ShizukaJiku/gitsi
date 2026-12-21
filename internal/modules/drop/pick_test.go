package drop

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// Item numbers only grow for the life of the hub, so they pass 999; ids are hexadecimal, so a prefix can be all digits.
func TestPickTellsNumbersFromIDs(t *testing.T) {
	items := []mailbox.Item{
		{ID: "aaaaaaaaaaaaaaaa", N: 1000},
		{ID: "042bbbbbbbbbbbbb", N: 7},
		{ID: "4567cccccccccccc", N: 42},
		{ID: "1000dddddddddddd", N: 8},
		{ID: "1234567890123456", N: 9},
	}
	for arg, want := range map[string]int{
		"1000":             0, // the number wins over an id that starts the same
		"042":              1, // no number is shown with a leading zero: an id prefix
		"42":               2,
		"4567":             2, // no item has that number: an id prefix
		"1000d":            3,
		"1234567890123456": 4, // a whole id made of digits
	} {
		got, err := pick(items, []string{arg})
		if err != nil || len(got) != 1 || got[0].ID != items[want].ID {
			t.Errorf("pick(%q) = %+v, %v; want %s", arg, got, err, items[want].ID)
		}
	}
	// A short number that no longer exists never falls back to an id that starts with it.
	for _, arg := range []string{"45", "123", "99999999999999999999", "-7", "+7", ""} {
		if got, err := pick(items, []string{arg}); err == nil {
			t.Errorf("pick(%q) = %+v, want an error", arg, got)
		}
	}
}
