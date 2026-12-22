package shellcmd

import (
	"bytes"
	"io"
	"unicode/utf8"
)

// maxHeld is how much of an unfinished line a Decoder keeps while it cannot tell its encoding.
const maxHeld = 64 << 10

// Decoder passes a program's output on as UTF-8 text with LF line ends, whatever the program writes: on Windows many still use the
// system's OEM code page, and one command may mix both. Each line is taken as UTF-8 when it is valid and as OEM otherwise. What
// arrives goes on at once, except a character or a CRLF cut in two, and an OEM line until it ends. It is for text: a binary
// output does not survive it. Close passes on what was held; it does not close the destination.
type Decoder struct {
	to   io.Writer
	held []byte
}

// NewDecoder returns a Decoder that writes to w.
func NewDecoder(w io.Writer) *Decoder { return &Decoder{to: w} }

// Write implements io.Writer.
func (d *Decoder) Write(p []byte) (int, error) {
	d.held = append(d.held, p...)
	var out []byte
	for {
		i := bytes.IndexAny(d.held, "\r\n")
		if i < 0 || d.held[i] == '\r' && i+1 == len(d.held) { // the LF of a CRLF may still come
			break
		}
		out = append(out, toUTF8(d.held[:i])...)
		if d.held[i] == '\r' && d.held[i+1] == '\n' {
			i++
		}
		out = append(out, d.held[i])
		d.held = d.held[i+1:]
	}
	if n := whole(d.held); utf8.Valid(d.held[:n]) {
		out = append(out, d.held[:n]...)
		d.held = d.held[n:]
	} else if len(d.held) > maxHeld {
		out = append(out, toUTF8(d.held)...)
		d.held = nil
	}
	d.held = bytes.Clone(d.held) // what went on is not kept alive
	if len(out) > 0 {
		if _, err := d.to.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Close writes what was held.
func (d *Decoder) Close() error {
	if len(d.held) == 0 {
		return nil
	}
	out := toUTF8(d.held)
	d.held = nil
	_, err := d.to.Write(out)
	return err
}

// whole is the length of p without a final CR or a final character that is not complete.
func whole(p []byte) int {
	if n := len(p); n > 0 && p[n-1] == '\r' {
		return n - 1
	}
	for i := len(p) - 1; i >= 0 && i >= len(p)-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if !utf8.FullRune(p[i:]) {
				return i
			}
			break
		}
	}
	return len(p)
}

func toUTF8(p []byte) []byte {
	if utf8.Valid(p) {
		return p
	}
	return bytes.ToValidUTF8(fromOEM(p), []byte("\uFFFD"))
}
