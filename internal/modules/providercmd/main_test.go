package providercmd

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func TestMain(m *testing.M) { testhome.Run(m) }

func TestAddListRemove(t *testing.T) {
	cfg := &config.Config{Role: config.RoleEdge}
	if err := cfg.Update(func(d *config.Config) error { *d = *cfg; return nil }); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
	ctx := context.Background()
	if err := add(ctx, env, []string{"vault", "--", "vault", "read", "-f"}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Providers["vault"]; strings.Join(got, " ") != "vault read -f" {
		t.Fatalf("providers = %v", cfg.Providers)
	}
	if add(ctx, env, []string{"azd-token", "x"}) == nil || add(ctx, env, []string{"bad name", "x"}) == nil || add(ctx, env, []string{"x"}) == nil {
		t.Fatal("built-in, invalid names and a missing command must be refused")
	}
	out.Reset()
	if err := ls(ctx, env, nil); err != nil || !strings.Contains(out.String(), "vault: vault read -f") {
		t.Fatalf("%v %q", err, out.String())
	}
	if err := rm(ctx, env, []string{"vault"}); err != nil || len(cfg.Providers) != 0 || rm(ctx, env, []string{"vault"}) == nil {
		t.Fatalf("%v %v", err, cfg.Providers)
	}
}

func TestListJSONIncludesBuiltinAndSortedCommands(t *testing.T) {
	for _, providers := range []map[string][]string{nil, {}, {"zeta": {"tool", "--value", "two words"}, "alpha": {"other"}}} {
		var out bytes.Buffer
		env := &module.Env{Config: &config.Config{Providers: providers}, Stdout: &out, Stderr: &out, JSON: true}
		if err := ls(context.Background(), env, nil); err != nil {
			t.Fatal(err)
		}
		var got []struct {
			Name    string   `json:"name"`
			Builtin bool     `json:"builtin"`
			Command []string `json:"command"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("invalid provider list %q: %v", out.String(), err)
		}
		if len(got) != len(providers)+1 {
			t.Fatalf("providers = %s", out.String())
		}
		if got[0].Name != "azd-token" || !got[0].Builtin || len(got[0].Command) != 0 {
			t.Fatalf("builtin = %+v", got[0])
		}
		if len(providers) > 0 {
			for i, name := range []string{"alpha", "zeta"} {
				entry := got[i+1]
				if entry.Name != name || entry.Builtin || !reflect.DeepEqual(entry.Command, providers[name]) {
					t.Fatalf("entry = %+v", entry)
				}
			}
		}
	}
}
