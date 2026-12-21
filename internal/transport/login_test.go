package transport

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// runOnly answers Run with res and err; the rest of Transport is never called by Login.
type runOnly struct {
	Transport
	res Result
	err error
}

func (r runOnly) Run(context.Context, string) (Result, error) { return r.res, r.err }

// Login passes on what ssh explained as it is, and reads any other answer than the probe's as a failure with its output.
func TestLogin(t *testing.T) {
	ctx := context.Background()
	if err := Login(ctx, runOnly{res: Result{Stdout: "gitsi-ok\r\n"}}); err != nil {
		t.Fatalf("the probe answered: %v", err)
	}
	fe := fault.New(fault.Auth, "refused", "")
	if err := Login(ctx, runOnly{err: fe}); !errors.Is(err, fe) {
		t.Fatalf("ssh's own explanation is kept: %v", err)
	}
	err := Login(ctx, runOnly{res: Result{Stdout: "welcome", Stderr: "bad shell", ExitCode: 1}})
	if err == nil || !strings.Contains(err.Error(), "exit code 1") || !strings.Contains(err.Error(), "welcome bad shell") {
		t.Fatalf("another answer: %v", err)
	}
}
