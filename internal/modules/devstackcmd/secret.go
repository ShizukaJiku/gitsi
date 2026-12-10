package devstackcmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const maxSecret = 64 << 10

// readSecret reads one value from in. From a terminal it prompts on out and does not echo; from anything else (a pipe, a
// file) it reads one line. It is a variable so tests can supply the value.
var readSecret = func(in io.Reader, out io.Writer, prompt string) (string, error) {
	if f, ok := in.(*os.File); ok {
		if restore, hidden := noEcho(f); hidden {
			defer restore()
			fmt.Fprint(out, prompt)
			defer fmt.Fprintln(out)
		}
	}
	line, err := bufio.NewReader(io.LimitReader(in, maxSecret+1)).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no value was provided")
	}
	if len(line) > maxSecret {
		return "", errors.New("the value is too long")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// askValue reads one line through br (shared by the prompts of one run, so a pipe is not read ahead and lost). A hidden value
// is read with the terminal's echo off when in is a terminal; a visible one is just prompted. An empty line is an answer: skip.
func askValue(in io.Reader, br *bufio.Reader, out io.Writer, prompt string, hidden bool) (string, error) {
	if f, ok := in.(*os.File); ok && hidden {
		if restore, off := noEcho(f); off {
			defer restore()
			defer fmt.Fprintln(out)
		}
	}
	fmt.Fprint(out, prompt)
	line, err := br.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no more input")
	}
	return strings.TrimRight(line, "\r\n"), nil
}
