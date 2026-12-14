package provision

import (
	"context"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigCompletionFiltersHubSettingsAndOffersOnOffValues(t *testing.T) {
	env := &module.Env{Config: config.Default()}
	if got := completeConfig(context.Background(), env, nil); !slices.Equal(got, []string{"show", "get", "set", "path"}) {
		t.Fatalf("top-level completions = %v", got)
	}
	edgeKeys := completeConfig(context.Background(), env, []string{"get"})
	if slices.Contains(edgeKeys, "home") || slices.Contains(edgeKeys, "repos_dir") || !slices.Contains(edgeKeys, "hub.host") {
		t.Fatalf("edge completions contain wrong settings: %v", edgeKeys)
	}
	if got := completeConfig(context.Background(), env, []string{"set", "watch.auto_update"}); !slices.Equal(got, []string{"on", "off"}) {
		t.Fatalf("boolean completions = %v", got)
	}
	if got := completeConfig(context.Background(), env, []string{"set", "hub.host"}); got != nil {
		t.Fatalf("non-boolean completions = %v", got)
	}
	env.Config.Role = config.RoleHub
	if got := completeConfig(context.Background(), env, []string{"set"}); !slices.Contains(got, "home") || !slices.Contains(got, "repos_dir") {
		t.Fatalf("hub completions omit layout settings: %v", got)
	}
}

func TestSetupKeyCommandRejectsBadArgumentsAndNeedsHubConfiguration(t *testing.T) {
	env, _, _ := cfgEnv(t, config.RoleEdge)
	if err := setupKeyCmd(context.Background(), env, []string{"-unknown"}); err == nil {
		t.Fatal("unknown setup key flag must be rejected")
	}
	if err := setupKeyCmd(context.Background(), env, []string{"extra"}); err == nil {
		t.Fatal("positional setup key argument must be rejected")
	}
	env.Config.Hub = config.Hub{}
	if err := setupKeyCmd(context.Background(), env, nil); err == nil {
		t.Fatal("key rotation without a configured hub must fail")
	}
}
