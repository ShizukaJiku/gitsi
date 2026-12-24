package devstack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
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
	for name, value := range services {
		service, _ := value.(map[string]any)
		volumes, _ := service["volumes"].([]any)
		for _, value := range volumes {
			volume, _ := value.(map[string]any)
			if place && volume["type"] == "bind" && volume["read_only"] != true {
				if err := e.noteWritable(name, volume); err != nil {
					return nil, err
				}
			}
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

// noteWritable records what a path of this revision of a registered project has before a service writes in it, for writtenSince, and says
// that what it writes in a folder stays there.
func (e Engine) noteWritable(service string, volume map[string]any) error {
	source, _ := volume["source"].(string)
	rel, ok := relativeTo(e.Source, source)
	if source == "" || !ok {
		return nil
	}
	if snapshots, digest := filepath.Split(e.Source); filepath.Base(snapshots) == "snapshots" && projectDigest.MatchString(digest) {
		record := filepath.Join(filepath.Dir(filepath.Clean(snapshots)), digest+writableRecord)
		known := map[string]map[string]string{}
		raw, err := readOptional(record)
		if err == nil && raw != nil {
			err = json.Unmarshal(raw, &known)
		}
		if err != nil {
			return err
		}
		if _, noted := known[filepath.ToSlash(rel)]; !noted {
			known[filepath.ToSlash(rel)] = treeFiles(source)
			if raw, err = json.Marshal(known); err != nil {
				return err
			}
			if err := fsx.WriteFileAtomic(record, raw, 0o600); err != nil {
				return err
			}
		}
	}
	if info, err := os.Stat(source); err == nil && !info.IsDir() {
		return nil
	}
	e.report(fmt.Sprintf("Warning: what %s writes in the project's folder %s stays in this revision of the project, and the next edit starts without it: use a named volume to keep it, or mount it read-only", service, filepath.ToSlash(rel)))
	return nil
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
	// beside the copy, outside what is mounted: which project path it is, so a later plan can say what changed in it
	if err := os.WriteFile(filepath.Join(tmp, sourceRecord), []byte(filepath.ToSlash(rel)), 0o644); err != nil {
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

// sourceRecord is the file beside a mounted copy that names the project path it was copied from.
const sourceRecord = ".source"

// mountedChanges names the files that differ between the copy a running container mounts (the mount's JSON, as Compose gives it)
// and the project's current content at the path that copy came from, at most six. It is "" when that cannot be told: the mount
// is not a copy of the project's files, or the copy predates the record of its path.
func (e Engine) mountedChanges(raw json.RawMessage) string {
	var mount struct{ Source string }
	if json.Unmarshal(raw, &mount) != nil || mount.Source == "" {
		return ""
	}
	if _, ok := relativeTo(filepath.Join(e.Work, "mounts"), mount.Source); !ok {
		return ""
	}
	rel, err := os.ReadFile(filepath.Join(filepath.Dir(mount.Source), sourceRecord))
	if err != nil {
		return ""
	}
	current := filepath.Join(e.Source, filepath.FromSlash(string(rel)))
	if _, ok := relativeTo(e.Source, current); !ok {
		return ""
	}
	old, now := treeFiles(mount.Source), treeFiles(current)
	var changed []string
	for name, sum := range now {
		if old[name] != sum {
			changed = append(changed, name)
		}
	}
	for name := range old {
		if _, kept := now[name]; !kept {
			changed = append(changed, name+" (removed)")
		}
	}
	if len(changed) == 0 {
		return ""
	}
	slices.Sort(changed)
	if len(changed) > 6 {
		changed = append(changed[:6], fmt.Sprintf("+%d more", len(changed)-6))
	}
	return strings.Join(changed, ", ")
}

// treeFiles is each regular file under path (a file or a folder), by its slash path relative to path, with its content's hash.
func treeFiles(path string) map[string]string {
	files := map[string]string{}
	_ = filepath.WalkDir(path, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(path, file)
		if rel == "." {
			rel = filepath.Base(file)
		}
		sum := sha256.Sum256(data)
		files[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return files
}
