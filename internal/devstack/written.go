package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// What a container writes in a folder of a registered project does not belong to one revision of it: it lives in <workspace>/data/<path>,
// which starts as the project's folder and gets from then on only what the project itself changes.

// writtenLabel makes Compose recreate the container when the project changes those files, as it does for what is mounted read-only.
const writtenLabel = "gitsi.project-files"

// writtenRecord is the file beside the folder with the project's files as they were last copied there, by path, with their hash.
const writtenRecord = ".project"

// writtenMount is where a service writes source, and the hash of what the project has there; "" to leave it as it is. running stops the
// service's containers and returns what starts them again: files being written are not copied.
func (e Engine) writtenMount(source string, place bool, running func() func()) (dest, hash string, err error) {
	rel, ok := relativeTo(e.Source, source)
	if source == "" || !ok || rel == "." {
		return "", "", nil
	}
	info, err := os.Lstat(source)
	missing := os.IsNotExist(err)
	if err != nil && !missing || err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		return "", "", nil // Compose reports it
	}
	if !missing {
		dir, input := filepath.Dir(source), filepath.Base(source)
		if info.IsDir() {
			dir, input = source, "."
		}
		if _, err := hashInputs(dir, []string{input}); err != nil {
			if place {
				e.report("Warning: what is written in " + filepath.ToSlash(rel) + " stays in this revision of the project, and the next edit leaves it behind: " + firstLine(err))
			}
			return "", "", nil
		}
	}
	files := treeFiles(source)
	hash = fingerprint(files)
	home := filepath.Join(e.Work, "data", fingerprint(filepath.ToSlash(rel))[:32])
	dest = filepath.Join(home, filepath.Base(source))
	if !place {
		return dest, hash, nil
	}
	var before map[string]string
	raw, err := readOptional(filepath.Join(home, writtenRecord))
	if err != nil {
		return "", "", err
	}
	if raw == nil {
		defer running()() // the containers of before write in the project's folder
		files = treeFiles(source)
	} else if err := json.Unmarshal(raw, &before); err != nil {
		return "", "", err
	}
	if raw != nil && maps.Equal(before, files) {
		return dest, hash, nil
	}
	if err := e.bringProjectFiles(source, dest, before, files, missing || info.IsDir()); err != nil {
		return "", "", err
	}
	if raw, err = json.Marshal(files); err != nil {
		return "", "", err
	}
	return dest, hash, os.WriteFile(filepath.Join(home, writtenRecord), raw, 0o600)
}

// bringProjectFiles copies to dest the files of source that the project changed since before, and removes the ones it removed. A file
// that the container changed too is the container's. They are written in place: a container may mount one alone.
func (e Engine) bringProjectFiles(source, dest string, before, files map[string]string, isDir bool) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	at := func(root, name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	if !isDir {
		at = func(root, _ string) string { return root }
	} else if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	} else if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(source, path)
		return os.MkdirAll(filepath.Join(dest, rel), 0o755)
	}); err != nil {
		return err
	}
	now := treeFiles(dest)
	for _, name := range sortedKeys(files) {
		have, exists := now[name]
		if before[name] == files[name] || have == files[name] {
			continue
		}
		if exists && have != before[name] {
			e.report("Warning: " + name + " changed in the project and in the container, which keeps its own: " + filepath.ToSlash(at(dest, name)))
			continue
		}
		info, err := os.Stat(at(source, name))
		if err != nil {
			return err
		}
		body, err := os.ReadFile(at(source, name))
		if err != nil {
			return err
		}
		if err := os.WriteFile(at(dest, name), body, info.Mode().Perm()); err != nil {
			return err
		}
	}
	for name, sum := range before {
		if _, kept := files[name]; !kept && now[name] == sum {
			if err := os.Remove(at(dest, name)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

// pauseService stops the running containers of a Compose service and returns what starts them again.
func (e Engine) pauseService(project, service string) func() {
	docker := func(args ...string) ([]byte, error) {
		return e.Run(context.Background(), e.Work, nil, nil, append(e.docker(), args...)...)
	}
	out, err := docker("ps", "-q", "--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service="+service)
	ids := strings.Fields(string(out))
	if err != nil || len(ids) == 0 {
		return func() {}
	}
	e.report("Moving what " + service + " writes out of the project's folder; it stops for a moment")
	if _, err := docker(append([]string{"stop"}, ids...)...); err != nil {
		e.report(fmt.Sprintf("Warning: %s could not be stopped, and what it writes now may not be copied whole: %s", service, firstLine(err)))
	}
	return func() {
		if _, err := docker(append([]string{"start"}, ids...)...); err != nil {
			e.report(fmt.Sprintf("Warning: %s was not started again: %s", service, firstLine(err)))
		}
	}
}
