package devstack

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// missingTool says why a tool is not found and what to change: from the edge the build runs in an SSH session, whose view of the
// machine differs from the hub's console.
func missingTool(tool string, dirs []string, look func(string) (string, error)) string {
	for _, dir := range dirs {
		if real := linkTarget(dir); real != "" {
			// Windows may refuse to follow, from a service session, a link the account created: it then looks like a missing folder
			if _, err := look(filepath.Join(real, tool)); err == nil {
				return fmt.Sprintf("%s was not found: %s goes through a link this session cannot follow. Add the real folder to the account's PATH: %s", tool, dir, real)
			}
		}
	}
	return fmt.Sprintf("%s was not found in the PATH of this session. Add its folder to the account's PATH on the build host; from the edge, check with: ssh gitsi-hub 'Get-Command %s'", tool, tool)
}

// brokenTool reports a tool that is found but does not run, with the links inside its installation (<home>/bin/<tool>): from an
// SSH session they can look like missing files.
func brokenTool(tool, path string, cause error) string {
	home := filepath.Dir(filepath.Dir(path))
	var links []string
	for _, pattern := range []string{"*", filepath.Join("*", "*")} {
		matches, _ := filepath.Glob(filepath.Join(home, pattern))
		for _, p := range matches {
			if _, err := os.Readlink(p); err == nil {
				links = append(links, p)
			}
		}
	}
	text := fmt.Sprintf("%s does not run in this session: %v", tool, cause)
	if len(links) > 0 {
		text += fmt.Sprintf("\nIts installation has links this session may not follow (%s): use a copy of %s without links and put its bin folder first in the account's PATH", strings.Join(links, ", "), home)
	}
	return text
}

// linkTarget is dir with its innermost link or junction replaced by what it points to, or "" when it has none.
func linkTarget(dir string) string {
	suffix := ""
	for p := filepath.Clean(dir); ; {
		if target, err := os.Readlink(p); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			return filepath.Join(target, suffix)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p, suffix = parent, filepath.Join(filepath.Base(p), suffix)
	}
}

// jdkProblem checks the JDK a Maven recipe will use, chosen as mavenCommand chooses it, before anything is built.
func jdkProblem(version string, env map[string]string, runJava func() error) string {
	name := "JDK_" + version
	jdk := env[name]
	if jdk == "" {
		jdk = os.Getenv(name)
	}
	javac := "javac"
	if runtime.GOOS == "windows" {
		javac += ".exe"
	}
	if jdk != "" {
		if _, err := os.Stat(filepath.Join(jdk, "bin", javac)); err != nil {
			return fmt.Sprintf("%s points to %s, which has no bin/%s: set it to a JDK %s folder", name, jdk, javac, version)
		}
	} else if os.Getenv("JAVA_HOME") == "" && runJava() != nil {
		return fmt.Sprintf("there is no working Java in this session: set %s on the build host to a JDK %s folder", name, version)
	}
	return ""
}

func javaStarts() error { return procx.Background(exec.Command("java", "-version")).Run() }
