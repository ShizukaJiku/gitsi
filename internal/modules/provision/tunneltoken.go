package provision

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/wstunnel"
)

// tunnelTokenCmd saves the service token `gitsi tunnel-proxy` shows the tunnel's access policy, in a file only the user can read.
// It reads the client id and the secret from stdin, one per line, so they never end up in the shell's history or in
// config.json, which `gitsi config` prints (D49).
func tunnelTokenCmd(_ context.Context, env *module.Env, args []string) error {
	flags := module.NewFlagSet("setup tunnel-token", env.Stderr)
	remove := flags.Bool("remove", false, "delete the saved token")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("usage: gitsi setup tunnel-token   (the client id and the secret on stdin, one per line), or -remove")
	}
	p, err := wstunnel.TokenPath()
	if err != nil {
		return err
	}
	if *remove {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		fmt.Fprintf(env.Stdout, "Removed %s\n", p)
		return nil
	}
	in := bufio.NewReader(env.Stdin)
	ask := func(prompt string) string {
		if interactive(env) {
			fmt.Fprint(env.Stderr, prompt)
		}
		line, _ := in.ReadString('\n')
		return strings.TrimSpace(line)
	}
	tok := wstunnel.Token{ClientID: ask("Client id: "), ClientSecret: ask("Client secret: ")}
	if err := tok.Valid(); err != nil {
		return fmt.Errorf("%w; nothing was saved", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	if err := writeOwnOnly(p, b); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Saved the tunnel's service token in %s (only you can read it).\n", p)
	fmt.Fprintln(env.Stdout, `To use it: gitsi config set hub.tunnel_command "gitsi tunnel-proxy %h"`)
	return nil
}
