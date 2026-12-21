package doctor

import (
	"context"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/layout"
)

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
