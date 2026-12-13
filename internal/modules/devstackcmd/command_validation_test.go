package devstackcmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestCheckoutAndDevelopValidateArgumentsBeforeIO(t *testing.T) {
	env := &module.Env{Stderr: &bytes.Buffer{}, Config: &config.Config{}}
	if err := checkout(context.Background(), env, nil); err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack checkout") {
		t.Fatalf("checkout without a service = %v", err)
	}
	if err := checkout(context.Background(), env, []string{"--unknown"}); err == nil {
		t.Fatal("unknown checkout option accepted")
	}
	if err := develop(context.Background(), env, "debug", []string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack debug") {
		t.Fatalf("develop with a positional argument = %v", err)
	}
	if err := develop(context.Background(), env, "test", []string{"--unknown"}); err == nil {
		t.Fatal("unknown develop option accepted")
	}
}
