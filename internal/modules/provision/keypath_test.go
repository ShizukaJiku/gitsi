package provision

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// The configuration refuses such a key when it loads, and the machine is left without a hub: it is refused before any change.
func TestAKeyPathTheConfigurationRefusesChangesNothing(t *testing.T) {
	oldCheck := initConnectionCheck
	initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) { return transport.Result{}, nil }
	t.Cleanup(func() { initConnectionCheck = oldCheck })
	line := "192.0.2.1 " + strings.Join(strings.Fields(edPub)[:2], " ")
	for name, run := range map[string]func(*module.Env, string) error{
		"setup edge": func(env *module.Env, key string) error {
			return initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-key", key})
		},
		"setup move": func(env *module.Env, key string) error {
			_, err := dialNewHub(t.Context(), env, "192.0.2.1", "ana", 0, key, false)
			return err
		},
		"setup key": func(env *module.Env, key string) error {
			env.Config.Hub = config.Hub{Host: "192.0.2.1", User: "ana", KeyFile: "C:/k/old", OS: "windows"}
			unused := transport.Transport(nil)
			_, err := RotateKey(t.Context(), KeyDeps{Current: unused, Keygen: sshKeygen, Out: env.Stdout}, env.Config, KeyOptions{NewKey: key})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, out, home := edgeEnv(t)
			withScanner(t, scanner(line, nil))
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("it went on to use the hub: %v", p)
				}
			}()
			err := run(env, filepath.Join(home, "o'brien key"))
			if err == nil || !strings.Contains(err.Error(), "invalid key path") {
				t.Errorf("%v\n%s", err, out)
			}
			if left, _ := os.ReadDir(home); len(left) != 0 {
				t.Errorf("it left %v", left)
			}
		})
	}
}
