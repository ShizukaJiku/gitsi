package remote

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

type fakeShell struct {
	scriptTr
	code, opened int
}

func (f *fakeShell) Shell(context.Context, io.Reader, io.Writer, io.Writer) (int, error) {
	f.opened++
	return f.code, nil
}

func TestConnectOpensAShellOnlyAtATerminal(t *testing.T) {
	tr := &fakeShell{}
	e := envWith(t, &tr.scriptTr)
	e.Transport = tr
	e.Stdout, e.Stderr = io.Discard, io.Discard
	if err := connectCmd(context.Background(), e, nil); err == nil || tr.opened != 0 {
		t.Fatalf("without a terminal: %v, opened %d", err, tr.opened)
	}
	old := atTerminal
	atTerminal = func(*module.Env) bool { return true }
	t.Cleanup(func() { atTerminal = old })
	if err := connectCmd(context.Background(), e, []string{"dir"}); err == nil || tr.opened != 0 {
		t.Fatalf("a command belongs to run: %v", err)
	}
	if err := connectCmd(context.Background(), e, nil); err != nil || tr.opened != 1 {
		t.Fatalf("%v, opened %d", err, tr.opened)
	}
	tr.code = 5
	var xe *module.ExitError
	if err := connectCmd(context.Background(), e, nil); !errors.As(err, &xe) || xe.Code != 5 {
		t.Fatalf("the shell's exit code is the command's: %v", err)
	}
}
