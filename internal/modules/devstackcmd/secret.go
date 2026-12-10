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
