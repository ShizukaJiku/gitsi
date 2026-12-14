//go:build !windows

package remote

import (
	"encoding/base64"
	"os/exec"
	"unicode/utf16"
)

func testDetachWorker(*exec.Cmd) {}

func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}
