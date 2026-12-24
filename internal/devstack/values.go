package devstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func checkValue(key, value string) error {
	upper := strings.ToUpper(key)
	if !variablePattern.MatchString(key) || strings.HasPrefix(upper, "COMPOSE_") ||
		strings.HasPrefix(upper, "GITSI_") || upper == "DOCKER_HOST" || upper == "DOCKER_CONTEXT" ||
		upper == "PATH" || strings.ContainsRune(value, 0) {
		return fmt.Errorf("unsupported variable %q", key)
	}
	return nil
}

func (e Engine) valuesFile(edge bool) (string, error) {
	if edge {
		return "edge-" + e.Env + ".json", nil
	}
	env, err := e.environment()
	if err != nil {
		return "", err
	}
	if env.Private == "" {
		return "", errors.New("the environment has no private values file in the manifest")
	}
	return filepath.FromSlash(env.Private), nil
}

func readValues(root *os.Root, file string) (map[string]string, error) {
	raw, err := root.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(bytes.TrimSpace(raw)) == 0 {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	values, err := ParseValues(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return values, nil
}

// commentedValue is a quoted value with a comment after it.
var commentedValue = regexp.MustCompile("^(\"[^\"]*\"|'[^']*')\\s+#")

// ParseValues reads a private JSON string map without permitting null values.
func ParseValues(raw []byte) (map[string]string, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(raw) {
		return nil, errors.New("private JSON must be encoded as UTF-8")
	}
	var input map[string]*string
	if json.Unmarshal(raw, &input) != nil || input == nil {
		return nil, errors.New("input must contain a JSON string map")
	}
	values := make(map[string]string, len(input))
	for key, value := range input {
		if value == nil {
			return nil, fmt.Errorf("private value %q must be a string", key)
		}
		if err := checkValue(key, *value); err != nil {
			return nil, err
		}
		values[key] = *value
	}
	return values, nil
}

// UpdateValues merges machine-owned values into the project's private configuration.
func (e Engine) UpdateValues(edge bool, updates map[string]string) error {
	for key, value := range updates {
		if err := checkValue(key, value); err != nil {
			return err
		}
	}
	file, err := e.valuesFile(edge)
	if err != nil {
		return err
	}
	release, err := lock(e.Work)
	if err != nil {
		return err
	}
	defer release()
	root, err := os.OpenRoot(e.Work)
	if err != nil {
		return err
	}
	defer root.Close()
	values, err := readValues(root, file)
	if err != nil {
		return err
	}
	maps.Copy(values, updates)
	data, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return err
	}
	parent := filepath.Dir(file)
	if err := root.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	// Resolve the directory inside the root before handing it to the atomic writer.
	if parent != "." {
		info, err := root.Lstat(parent)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("private values directory must be a directory inside the workspace")
		}
	}
	return fsx.WriteFileAtomic(filepath.Join(e.Work, file), append(data, '\n'), 0o600)
}

// LoadEdgeValues loads the edge's private input without including it in requests to the hub.
func (e *Engine) LoadEdgeValues() error {
	root, err := os.OpenRoot(e.Work)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := e.valuesFile(true)
	if err != nil {
		return err
	}
	e.EdgeValues, err = readValues(root, file)
	return err
}

// HubValue is the hub's value of a variable: the private one, else the process environment's.
func (e Engine) HubValue(key string) string {
	if value := e.Private[key]; value != "" {
		return value
	}
	return os.Getenv(key)
}

func (e Engine) EdgeValue(key string) string {
	if value, set := e.EdgeValues[key]; set {
		return value
	}
	return os.Getenv(key)
}

// ParseValuesInput reads values given by a person: a JSON string map, or a .env file (KEY=VALUE lines; "#" comments; an
// optional "export "; a value may be in single or double quotes; a double-quoted value may span lines, and "\n" in it is a
// newline, which is how a private key travels in one). Which one it is follows from the first character.
func ParseValuesInput(raw []byte) (map[string]string, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return ParseValues(raw)
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("values must be encoded as UTF-8")
	}
	values := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(string(trimmed), "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if quoted := commentedValue.FindStringSubmatch(value); quoted != nil {
			value = quoted[1]
		}
		if !ok {
			return nil, fmt.Errorf("line %d is not KEY=VALUE", i+1)
		}
		switch {
		case strings.HasPrefix(value, `"`):
			for !(len(value) >= 2 && strings.HasSuffix(value, `"`)) {
				if i+1 >= len(lines) {
					return nil, fmt.Errorf("%s: the quoted value never closes", key)
				}
				i++
				value += "\n" + lines[i]
			}
			value = strings.ReplaceAll(value[1:len(value)-1], `\n`, "\n")
		case strings.HasPrefix(value, `'`) && len(value) >= 2 && strings.HasSuffix(value, `'`):
			value = value[1 : len(value)-1]
		}
		if err := checkValue(key, value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, nil
}
