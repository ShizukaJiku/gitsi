package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/layout"
)

func TestDescribeKeepsFaultHintAndPlainErrorsReadable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"fault with hint", fmt.Errorf("wrapped: %w", fault.New(fault.Auth, "login rejected", "check the SSH key")), "login rejected -> check the SSH key"},
		{"fault without hint", fault.New(fault.NotConfigured, "layout missing", ""), "layout missing"},
		{"plain error", errors.New("connection refused"), "connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := describe(tt.err); got != tt.want || strings.Contains(got, "wrapped:") {
				t.Fatalf("describe(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestResolveLayoutUsesProvidedFunctionOrReportsNotConfigured(t *testing.T) {
	cfg := config.Default()
	want := layout.Layout{Repos: "repos", Mailbox: "mail", Binary: "gitsi"}
	got, err := resolveLayout(context.Background(), cfg, Options{Layout: func(context.Context) (layout.Layout, error) { return want, nil }})
	if err != nil || got != want {
		t.Fatalf("provided layout = %#v, %v", got, err)
	}
	if _, err := resolveLayout(context.Background(), cfg, Options{}); err == nil {
		t.Fatal("missing layout function returned no error")
	} else if fe, ok := fault.As(err); !ok || fe.Kind != fault.NotConfigured {
		t.Fatalf("missing layout error = %v", err)
	}
}
