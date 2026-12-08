package devstackcmd

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// useSessionDockerConfig points the Docker commands of this request at <hub home>/docker-ssh. A DOCKER_CONFIG set by the
// account wins.
func useSessionDockerConfig(env *module.Env) error {
	if runtime.GOOS != "windows" || os.Getenv("DOCKER_CONFIG") != "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	own := filepath.Join(filepath.FromSlash(layout.ForHub(env.Config, home).Home), "docker-ssh")
	if err := sessionDockerConfig(filepath.Join(home, ".docker"), own); err != nil {
		return err
	}
	return os.Setenv("DOCKER_CONFIG", own)
}

// sessionDockerConfig writes in own a copy of the account's Docker configuration (user) without its credential store. Windows
// does not open that store from an SSH session, and Docker asks it even for public images. The user's files are only read.
func sessionDockerConfig(user, own string) error {
	var from, to struct {
		Auths          map[string]map[string]string `json:"auths"`
		CurrentContext string                       `json:"currentContext,omitempty"`
		PluginDirs     []string                     `json:"cliPluginsExtraDirs,omitempty"`
		Plugins        json.RawMessage              `json:"plugins,omitempty"`
		Features       json.RawMessage              `json:"features,omitempty"`
	}
	raw, err := os.ReadFile(filepath.Join(user, "config.json"))
	if err == nil {
		err = json.Unmarshal(raw, &from)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	to = from
	to.PluginDirs = append(to.PluginDirs, filepath.Join(user, "cli-plugins"))
	// with no entry at all the client picks the Windows store by itself; logins kept in the file keep working
	to.Auths = map[string]map[string]string{"gitsi.invalid": {}}
	for registry, auth := range from.Auths {
		if auth["auth"] != "" || auth["identitytoken"] != "" {
			to.Auths[registry] = auth
		}
	}
	out, err := json.MarshalIndent(to, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(own, 0o700); err != nil {
		return err
	}
	if err := copyContexts(filepath.Join(user, "contexts"), filepath.Join(own, "contexts")); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(own, "config.json"), out, 0o600)
}

func copyContexts(from, to string) error {
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return fsx.WriteFileAtomic(filepath.Join(to, rel), b, 0o600)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
