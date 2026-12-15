package devstack

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// genericFailure is what says why in any stack, tried after the manifest's failure_patterns.
var genericFailure = regexp.MustCompile(`\b(ERROR|FATAL|PANIC)\b|^panic:|Exception\b`)

var stackFrame = regexp.MustCompile(`^\s+at `)

// causeLines is the last line matching the first pattern that matches at all, with what follows it: the manifest orders its
// patterns by how well they explain a failure. Stack frames are left out. Empty when nothing matches.
func causeLines(log string, patterns []string) string {
	lines := strings.Split(log, "\n")
	lines = slices.DeleteFunc(lines, stackFrame.MatchString)
	var expressions []*regexp.Regexp
	for _, pattern := range patterns {
		if expression, err := regexp.Compile(pattern); err == nil { // validated with the manifest
			expressions = append(expressions, expression)
		}
	}
	for _, expression := range append(expressions, genericFailure) {
		for i := len(lines) - 1; i >= 0; i-- {
			if expression.MatchString(lines[i]) {
				text := strings.Join(lines[i:min(len(lines), i+8)], "\n")
				return strings.ToValidUTF8(text[:min(len(text), 2000)], "")
			}
		}
	}
	return ""
}

// injected lists, per remote dependency, the names of the variables it gave this component: never their values.
func (e Engine) injected(component string) string {
	var out strings.Builder
	targets := e.Manifest.Environments[e.Env].Targets
	for _, dependency := range sortedKeys(targets) {
		if keys := sortedKeys(targets[dependency].Bindings[component].Env); len(keys) > 0 {
			fmt.Fprintf(&out, "\ninjected by %s (remote): %s", dependency, strings.Join(keys, ", "))
		}
	}
	return out.String()
}

// serviceLogs says why a service failed, ready to follow an error message: the cause found in its log (or its last lines), the
// variables it was given and where the whole log was saved, with private values hidden. It is read when the service fails,
// before the rollback replaces the container and the log is gone. One file per component, so nothing piles up.
func (e Engine) serviceLogs(compose func(...string) ([]byte, error), component, service string) string {
	out, err := compose("logs", "--no-color", "--no-log-prefix", service)
	if err != nil {
		return ""
	}
	env := e.runtimeEnv()
	log := redactLog(out, env)
	if log == "" {
		return ""
	}
	text := "\n--- why " + service + " failed ---\n"
	if cause := causeLines(log, e.Manifest.FailurePatterns); cause != "" {
		text += cause
	} else {
		text = "\n--- last log lines of " + service + " ---\n" + failureTail(out, env, 15)
	}
	text += e.injected(component)
	path := filepath.Join(e.Work, "logs", component+".log")
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil && fsx.WriteFileAtomic(path, []byte(log+"\n"), 0o600) == nil {
		text += "\nfull log: " + path
	}
	return text
}
