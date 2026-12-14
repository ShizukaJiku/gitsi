package desktop

import "testing"

func TestOnGlyphMatchesRingPointAndPolylineStrokes(t *testing.T) {
	for _, tc := range []struct {
		name string
		part part
		x, y float64
		want bool
	}{
		{name: "ring stroke", part: ring(5, 5, 3), x: 8, y: 5, want: true},
		{name: "ring interior", part: ring(5, 5, 3), x: 5, y: 5},
		{name: "single point", part: line(2, 2), x: 2.5, y: 2.5, want: true},
		{name: "single point miss", part: line(2, 2), x: 5, y: 5},
		{name: "polyline segment", part: line(1, 4, 8, 4, 8, 9), x: 5, y: 4.5, want: true},
		{name: "polyline miss", part: line(1, 4, 8, 4), x: 5, y: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := onGlyph([]part{tc.part}, tc.x, tc.y); got != tc.want {
				t.Fatalf("onGlyph(%+v, %v, %v) = %v, want %v", tc.part, tc.x, tc.y, got, tc.want)
			}
		})
	}
}
