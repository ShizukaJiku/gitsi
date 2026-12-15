package devstack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// Starting Maven takes seconds on Windows and its answer rarely changes: a success is remembered for a day, for the same
// installation, JDK and kind of session (an SSH session can fail where the console works). Failures are never remembered.
const toolCheckFor = 24 * time.Hour

func toolCheckKey(mvn, java string, env map[string]string) string {
	modified := func(path string) time.Time {
		info, err := os.Stat(path)
		if err != nil {
			return time.Time{}
		}
		return info.ModTime()
	}
	jdk := env["JDK_"+java]
	if jdk == "" {
		jdk = os.Getenv("JDK_" + java)
	}
	return fingerprint([]any{mvn, modified(mvn), java, jdk, modified(jdk), os.Getenv("JAVA_HOME"), os.Getenv("SSH_CONNECTION") != ""})
}

func (e Engine) toolChecks() map[string]time.Time {
	checks := map[string]time.Time{}
	if raw, err := os.ReadFile(filepath.Join(e.Work, "tools.json")); err == nil {
		_ = json.Unmarshal(raw, &checks)
	}
	for key, at := range checks {
		if time.Since(at) > toolCheckFor {
			delete(checks, key)
		}
	}
	return checks
}

func (e Engine) rememberTool(key string) {
	checks := e.toolChecks()
	checks[key] = time.Now().UTC()
	if raw, err := json.Marshal(checks); err == nil && e.Work != "" {
		_ = fsx.WriteFileAtomic(filepath.Join(e.Work, "tools.json"), raw, 0o600) // a cache: losing it only repeats the check
	}
}
