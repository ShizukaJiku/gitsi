package devstack

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// contentMounts points what a Compose model mounts read-only from a registered project at <workspace>/mounts/<hash of that
// content>. A registered project lives in a folder named after the hash of all its files, and Compose recreates a container whose
// mount changes path: mounted from there, editing any file would recreate every service that mounts something. A project used
// from its own folder keeps its paths. Without place nothing is written: only the paths are worked out.
func (e Engine) contentMounts(model []byte, place bool) ([]byte, error) {
	if _, ok := relativeTo(e.Work, e.Source); !ok && !e.Transient {
		return model, nil
	}
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(model))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	moved := map[string]string{} // services share most of what they mount
	move := func(entry map[string]any, field string) error {
		source, _ := entry[field].(string)
		dest, done := moved[source]
		if !done {
			var err error
			if dest, err = e.contentMount(source, place); err != nil {
				return err
			}
			moved[source] = dest
		}
		if dest != "" {
			entry[field] = dest
		}
		return nil
	}
	services, _ := doc["services"].(map[string]any)
	for _, value := range services {
		service, _ := value.(map[string]any)
		volumes, _ := service["volumes"].([]any)
		for _, value := range volumes {
			volume, _ := value.(map[string]any)
			if volume["type"] == "bind" && volume["read_only"] == true {
				if err := move(volume, "source"); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, kind := range []string{"configs", "secrets"} {
		entries, _ := doc[kind].(map[string]any)
		for _, value := range entries {
			if entry, ok := value.(map[string]any); ok {
				if err := move(entry, "file"); err != nil {
					return nil, err
				}
			}
		}
	}
	return json.Marshal(doc)
}

// contentMount is where source is mounted from, "" to leave it as it is: it is not part of the project, or it cannot be read as
// plain files (the container then follows the project's folder, as if everything in it had changed).
func (e Engine) contentMount(source string, place bool) (string, error) {
	rel, ok := relativeTo(e.Source, source)
	if source == "" || !ok {
		return "", nil
	}
	info, err := os.Lstat(source)
	if err != nil {
		return "", nil // Compose reports what is missing
	}
	dir, input, name := filepath.Dir(source), filepath.Base(source), filepath.Base(source)
	if info.IsDir() {
		dir, input = source, "."
	}
	if rel == "." {
		name = "project" // its folder is named after the hash of every file
	}
	hash, err := hashInputs(dir, []string{input})
	if err != nil {
		if place {
			e.report("Warning: " + filepath.ToSlash(rel) + " is mounted from the project's folder, so any edit recreates what mounts it: " + firstLine(err))
		}
		return "", nil
	}
	home := filepath.Join(e.Work, "mounts", fingerprint([]string{name, hash}))
	dest := filepath.Join(home, name)
	if !place {
		return dest, nil
	}
	if _, err := os.Stat(home); err == nil {
		return dest, nil
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(home), ".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := copyTree(source, filepath.Join(tmp, name)); err != nil {
		return "", err
	}
	// MkdirTemp makes it private; a container's own user has to get through, as in the project's folder
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	return dest, os.Rename(tmp, home)
}

// copyTree copies a file or a folder of regular files, with their permissions.
func copyTree(source, dest string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := stageJar(path, target); err != nil { // a plain byte copy, despite the name
			return err
		}
		return os.Chmod(target, info.Mode().Perm())
	})
}

// relativeTo is path relative to parent, and whether it is parent or something inside it.
func relativeTo(parent, path string) (string, bool) {
	rel, err := filepath.Rel(parent, path)
	return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
