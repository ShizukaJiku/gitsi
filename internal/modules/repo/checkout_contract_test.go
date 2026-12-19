package repo

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestEnsureCheckoutContractEdges(t *testing.T) {
	tests := []struct {
		name       string
		run        gitx.Runner
		wantOutput string
		wantErr    bool
	}{
		{
			name: "already has a commit",
			run: func(_ context.Context, _ string, args ...string) (string, string, error) {
				if strings.Join(args, " ") != "rev-parse --verify --quiet HEAD" {
					t.Fatalf("unexpected git call: %v", args)
				}
				return "abc", "", nil
			},
		},
		{
			name: "no remote branches",
			run: func(_ context.Context, _ string, args ...string) (string, string, error) {
				if strings.Join(args, " ") == "branch -r" {
					return "", "", nil
				}
				if strings.Join(args, " ") == "rev-parse --verify --quiet HEAD" {
					return "", "missing", errors.New("missing")
				}
				t.Fatalf("unexpected git call: %v", args)
				return "", "", nil
			},
			wantOutput: "The repo is empty (no branches yet).\n",
		},
		{
			name: "checkout failure",
			run: func(_ context.Context, _ string, args ...string) (string, string, error) {
				switch strings.Join(args, " ") {
				case "rev-parse --verify --quiet HEAD":
					return "", "missing", errors.New("missing")
				case "branch -r":
					return "  origin/main", "", nil
				case "checkout main --":
					return "", "checkout rejected", errors.New("checkout")
				default:
					t.Fatalf("unexpected git call: %v", args)
					return "", "", nil
				}
			},
			wantErr: true,
		},
		{
			name: "selects first remote branch",
			run: func(_ context.Context, _ string, args ...string) (string, string, error) {
				switch strings.Join(args, " ") {
				case "rev-parse --verify --quiet HEAD":
					return "", "missing", errors.New("missing")
				case "branch -r":
					return "  origin/development\n  origin/main", "", nil
				case "checkout development --":
					return "", "", nil
				default:
					t.Fatalf("unexpected git call: %v", args)
					return "", "", nil
				}
			},
			wantOutput: "Default branch set to 'development'.\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &gitx.Git{Run: tt.run}
			var out strings.Builder
			err := ensureCheckout(context.Background(), &module.Env{Stdout: &out}, g, "origin")
			if (err != nil) != tt.wantErr {
				t.Fatalf("ensureCheckout error = %v, wantErr %v", err, tt.wantErr)
			}
			if got := out.String(); got != tt.wantOutput {
				t.Fatalf("output = %q, want %q", got, tt.wantOutput)
			}
		})
	}
}
