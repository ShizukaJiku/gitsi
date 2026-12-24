package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// What another hub needs to run the projects registered here (`gitsi setup move`). Only the registered revision and what the
// user configured: checkouts, generated files, containers and the applied state are made again by the next `up`.

// Root is the folder where a hub whose gitsi lives in home keeps its projects, one folder each.
func Root(home string) string {
	if dir := os.Getenv("GITSI_DEVSTACK_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(filepath.FromSlash(home), "devstack")
}

// Movable is a registered project as another hub would hold it.
type Movable struct {
	Name, Digest, Archive string
	// Files are the project's machine-owned files: the path inside the project's folder there, and the file here.
	Files map[string]string
	// Values are the private values files, with the folders they name already pointing to their place there.
	Values  map[string][]byte
	Folders []MovedFolder
	Notes   []string // what the user must know: a folder that is left behind
	Java    []string // JDK versions its builds use
	Tools   []string // programs its builds use
}

// MovedFolder is a folder (or file) of this machine that a private value names.
type MovedFolder struct {
	Key, Path string
	Files     int
	Bytes     int64
}

// maxMovedFiles bounds one folder of a private value: a value that names a whole disk or a home folder is not project data.
const maxMovedFiles = 5000

// Registered returns the registered revision of every project under root, by name.
func Registered(root string) (map[string]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := map[string]string{}
	for _, dir := range entries {
		if !dir.IsDir() {
			continue
		}
		info, _, err := RegisteredProject(filepath.Join(root, dir.Name()), "")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("registered project %s: %w", dir.Name(), err)
		}
		out[dir.Name()] = info.Digest
	}
	return out, nil
}

// Movables describes the projects registered under root for a hub that keeps its own under remoteRoot (with "/").
func Movables(ctx context.Context, run Runner, root, remoteRoot string) ([]Movable, error) {
	registered, err := Registered(root)
	if err != nil {
		return nil, err
	}
	var out []Movable
	for _, name := range slices.Sorted(maps.Keys(registered)) {
		work := filepath.Join(root, name)
		info, snapshot, err := RegisteredProject(work, registered[name])
		if err != nil {
			return nil, err
		}
		manifest, err := Read(ctx, run, filepath.Join(snapshot, "devstack.yml"))
		if err != nil {
			return nil, fmt.Errorf("registered project %s: %w", name, err)
		}
		m := Movable{Name: name, Digest: info.Digest, Archive: info.Archive, Files: map[string]string{}, Values: map[string][]byte{}}
		java, tools := map[string]bool{}, map[string]bool{}
		for _, c := range manifest.Components {
			if c.Build == nil {
				continue
			}
			for _, tool := range c.Build.Tools {
				tools[tool] = true
			}
			if c.Build.Maven != nil {
				java[c.Build.Maven.Java] = true
			}
		}
		m.Java, m.Tools = slices.Sorted(maps.Keys(java)), slices.Sorted(maps.Keys(tools))
		places := map[string]string{} // a folder here -> its place there: two values may name the same one
		for _, env := range manifest.Environments {
			if env.Private == "" || m.Values[env.Private] != nil {
				continue
			}
			if err := m.addValues(work, path.Join(remoteRoot, name), env.Private, places); err != nil {
				return nil, fmt.Errorf("project %s: %w", name, err)
			}
		}
		slices.SortFunc(m.Folders, func(a, b MovedFolder) int { return strings.Compare(a.Key, b.Key) })
		slices.Sort(m.Notes)
		out = append(out, m)
	}
	return out, nil
}

// addValues adds one private values file and the folders of this machine its values name.
func (m *Movable) addValues(work, remoteWork, file string, places map[string]string) error {
	raw, err := os.ReadFile(filepath.Join(work, filepath.FromSlash(file)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	values, err := ParseValues(raw)
	if err != nil {
		return fmt.Errorf("private values file %s: %w", file, err)
	}
	for _, key := range sortedKeys(values) {
		value := values[key]
		if !filepath.IsAbs(value) {
			continue
		}
		info, err := os.Stat(value)
		if err != nil {
			continue // a path inside a container, or one that is already missing here
		}
		from := filepath.Clean(value)
		place, known := places[from]
		if !known {
			place = "folders/" + key
			for n := 2; m.uses(places, place); n++ {
				place = fmt.Sprintf("folders/%s-%d", key, n)
			}
			folder := MovedFolder{Key: key, Path: value}
			files, size, links, err := movedFiles(from, info)
			if err != nil {
				m.Notes = append(m.Notes, fmt.Sprintf("%s: %s is not copied (%v): put it there and set the value with gitsi devstack config", key, value, err))
				continue
			}
			for rel, path := range files {
				m.Files[place+"/"+rel] = path
			}
			if len(links) > 0 {
				m.Notes = append(m.Notes, fmt.Sprintf("%s: the links under %s are not copied, make them there: %s", key, value, strings.Join(links, ", ")))
			}
			folder.Files, folder.Bytes = len(files), size
			m.Folders = append(m.Folders, folder)
			if !info.IsDir() {
				place += "/" + filepath.Base(from)
			}
			places[from] = place
		}
		values[key] = path.Join(remoteWork, place)
	}
	moved, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return err
	}
	m.Values[file] = append(moved, '\n')
	return nil
}

// uses reports whether something already goes to the folder place, also one that has no files to copy.
func (m *Movable) uses(places map[string]string, place string) bool {
	for _, to := range places {
		if to == place || strings.HasPrefix(to, place+"/") {
			return true
		}
	}
	for to := range m.Files {
		if strings.HasPrefix(to, place+"/") {
			return true
		}
	}
	return false
}

// movedFiles lists the regular files of a folder by relative path, without Git's own data: a checkout is copied as plain files.
// links are the entries that are neither files nor folders (symbolic links, junctions): they are not followed.
func movedFiles(root string, info os.FileInfo) (files map[string]string, size int64, links []string, err error) {
	if !info.IsDir() {
		return map[string]string{info.Name(): root}, info.Size(), nil, nil
	}
	files = map[string]string{}
	err = filepath.WalkDir(root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != root {
			if entry.Name() == ".git" {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if err := safe.FileName(entry.Name()); err != nil {
				return err
			}
		}
		if !entry.Type().IsRegular() {
			if rel, err := filepath.Rel(root, p); err == nil && !entry.IsDir() {
				links = append(links, filepath.ToSlash(rel))
			}
			return nil
		}
		if len(files) == maxMovedFiles {
			return fmt.Errorf("it holds more than %d files", maxMovedFiles)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = p
		size += info.Size()
		return nil
	})
	return files, size, links, err
}

// InstallRegistered registers, in a project's folder of this hub, a revision that another hub registered. Its source folder is
// not here, so there is nothing to compare it with later.
func InstallRegistered(work, digest, archive string) error {
	if err := os.MkdirAll(registrationDir(work), 0o700); err != nil {
		return err
	}
	release, err := lock(work)
	if err != nil {
		return err
	}
	defer release()
	dir := registrationDir(work)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := archiveDigest(f)
	if err != nil {
		return err
	}
	if actual != digest {
		return errors.New("registered project archive has a different SHA-256")
	}
	if _, err := unpackProject(dir, digest, f); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := fsx.RenameRetry(archive, filepath.Join(dir, digest+".tar.gz")); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, sourceFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(dir, registrationFile), []byte(digest+"\n"), 0o600)
}

// ToolProblems says what this machine lacks, in this session, to build projects that use these programs and JDK versions.
func ToolProblems(tools, java []string) []string {
	var problems []string
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			problems = append(problems, missingTool(tool, filepath.SplitList(os.Getenv("PATH")), exec.LookPath))
		}
	}
	for _, version := range java {
		name := "JDK_" + version
		if os.Getenv(name) != "" {
			if problem := jdkProblem(version, nil, javaStarts); problem != "" {
				problems = append(problems, problem)
			}
			continue
		}
		problem := fmt.Sprintf("%s is not set: set it, for the account, to a JDK %s folder", name, version)
		if found := installedJDK(version); found != "" {
			problem = fmt.Sprintf("%s is not set, and there is a JDK %s in %s: set it, for the account, to that folder", name, version, found)
		}
		problems = append(problems, problem)
	}
	return problems
}

// installedJDK looks for a JDK of a major version where IDEs leave them (~/.jdks), by its release file.
func installedJDK(version string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	named := []string{`JAVA_VERSION="` + version + `.`, `JAVA_VERSION="` + version + `"`}
	if version == "8" {
		named = append(named, `JAVA_VERSION="1.8.`) // how Java named its versions until 9
	}
	releases, _ := filepath.Glob(filepath.Join(home, ".jdks", "*", "release"))
	for _, file := range slices.Backward(releases) { // the last name is usually the newest
		raw, err := os.ReadFile(file)
		if err == nil && slices.ContainsFunc(named, func(s string) bool { return strings.Contains(string(raw), s) }) {
			return filepath.Dir(file)
		}
	}
	return ""
}
