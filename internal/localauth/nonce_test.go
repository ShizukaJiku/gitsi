package localauth

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

// The nonce is what the MAC proves possession of the key against: 16 to 64 bytes.
func TestGreetingNonceBounds(t *testing.T) {
	for size, ok := range map[int]bool{0: false, 15: false, 16: true, 64: true, 65: false} {
		greeting := `{"nonce":"` + strings.Repeat("n", size) + `"}` + "\n"
		_, err := Receive(bufio.NewReader(strings.NewReader(greeting)), io.Discard, NewKey(), "r", 100)
		if refused := err != nil && strings.Contains(err.Error(), "invalid greeting"); refused == ok {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
}
