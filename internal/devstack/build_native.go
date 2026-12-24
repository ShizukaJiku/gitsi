package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

func javaVersion(value string) bool {
	n, err := strconv.Atoi(value)
	return err == nil && n >= 8 && n < 100 && strconv.Itoa(n) == value
}

func (b Build) projectInputs() []string {
	inputs := b.Inputs
	if b.Maven != nil {
		inputs = slices.Concat(inputs, []string{b.Maven.Dockerfile})
	}
	if b.Docker != nil {
		inputs = slices.Concat(inputs, []string{b.Docker.Dockerfile})
		if b.Docker.Assets != "" {
			inputs = append(inputs, b.Docker.Assets)
		}
	}
	return inputs
}

func (e Engine) runBuild(ctx context.Context, build *Build, env map[string]string) (err error) {
	if build.Maven == nil { // a Maven build takes its turn itself, only while Maven runs
		release, slotErr := e.buildSlot(ctx)
		if slotErr != nil {
			return slotErr
		}
		defer func() {
			if err == nil { // what runBuild returns
				release()
			}
		}()
	}
	if len(build.Command) > 0 {
		_, err := e.Run(ctx, e.Source, env, nil, build.Command...)
		return err
	}
	logs := filepath.Join(e.Work, "build-logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return err
	}
	component := env["GITSI_DEVSTACK_COMPONENT"]
	filename := filepath.Join(logs, component+".log")
	if err := os.WriteFile(filename, nil, 0o600); err != nil {
		return err
	}
	env["GITSI_DEVSTACK_BUILD_LOG"] = filename
	common := []string{
		"--build-arg", "APP_NAME=" + component,
		"--build-arg", "GIT_BRANCH=" + env["GITSI_DEVSTACK_BRANCH"],
		"--build-arg", "GIT_COMMIT=" + env["GITSI_DEVSTACK_COMMIT"],
		"--build-arg", "GIT_DIRTY=" + env["GITSI_DEVSTACK_DIRTY"],
		"--build-arg", "BUILD_TIME=" + time.Now().UTC().Format(time.RFC3339Nano),
		"-t", env["GITSI_DEVSTACK_IMAGE"],
	}
	common = append(e.proxyBuildArgs(), common...)
	if build.Maven != nil {
		err = e.buildMaven(ctx, *build.Maven, env, common)
	} else {
		err = e.buildDocker(ctx, *build.Docker, env, common)
	}
	if err != nil {
		return fmt.Errorf("%w (see build-logs/%s.log on the hub)", err, component)
	}
	return nil
}

func (e Engine) buildDocker(ctx context.Context, recipe DockerImage, env map[string]string, common []string) error {
	repo := env["GITSI_DEVSTACK_REPO"]
	args := append(e.docker(), "build", "-f", filepath.Join(e.Source, recipe.Dockerfile))
	if recipe.Assets != "" {
		args = append(args, "--build-context", "devstack="+filepath.Join(e.Source, recipe.Assets))
	}
	for _, key := range sortedKeys(recipe.Args) {
		args = append(args, "--build-arg", key+"="+recipe.Args[key])
	}
	if raw, err := os.ReadFile(filepath.Join(repo, "package.json")); err == nil {
		var pkg struct{ Version string }
		if json.Unmarshal(raw, &pkg) != nil {
			return errors.New("cannot read application version from package.json")
		}
		args = append(args, "--build-arg", "APP_VERSION="+pkg.Version)
	} else if !os.IsNotExist(err) {
		return err
	}
	started := time.Now()
	defer e.reportBuildTool(env, "Docker", started)
	_, err := e.Run(ctx, e.Source, env, nil, append(append(args, common...), repo)...)
	return err
}

func (e Engine) buildMaven(ctx context.Context, recipe MavenImage, env map[string]string, common []string) error {
	repo := env["GITSI_DEVSTACK_REPO"]
	jdk := resolveJDK(recipe.Java, env)
	goals := []string{"package", "-DskipTests"}
	if recipe.SkipTestCompile {
		goals[1] = "-Dmaven.test.skip=true"
	}
	if e.Proxy != "" {
		settings, err := e.mavenProxySettings()
		if err != nil {
			return err
		}
		defer os.Remove(settings)
		goals = append(goals, "-gs", settings)
		trustStore, cleanup, err := e.javaTrustStore(ctx, jdk)
		if err != nil {
			return err
		}
		defer cleanup()
		if trustStore != "" {
			goals = append(goals, "-Djavax.net.ssl.trustStore="+trustStore, "-Djavax.net.ssl.trustStorePassword=changeit")
		}
	}
	release, err := e.buildSlot(ctx)
	if err != nil {
		return err
	}
	started := time.Now()
	_, err = e.Run(ctx, repo, env, nil, mavenCommand(recipe, env, goals...)...)
	// Concurrent Maven processes can lose the race for a lock file of the shared repository on Windows: nothing was built, so try again
	for retry := 0; retry < 2 && err != nil && strings.Contains(err.Error(), "Could not open file channel"); retry++ {
		e.report(fmt.Sprintf("Build tool: %s (Maven) lost a repository lock to another build, trying again", env["GITSI_DEVSTACK_COMPONENT"]))
		_, err = e.Run(ctx, repo, env, nil, mavenCommand(recipe, env, goals...)...)
	}
	e.reportBuildTool(env, "Maven", started)
	if err != nil {
		return err
	}
	release()
	jar, err := latestJar(filepath.Join(repo, "target"))
	if err != nil {
		return err
	}
	buildContext, err := os.MkdirTemp(e.Work, "jar-context-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(buildContext)
	if err := stageJar(jar, filepath.Join(buildContext, "app.jar")); err != nil {
		return err
	}
	version := "unknown"
	if match := jarVersion.FindStringSubmatch(filepath.Base(jar)); len(match) == 2 {
		version = match[1]
	}
	args := append(e.docker(), "build", "-f", filepath.Join(e.Source, recipe.Dockerfile), "--build-arg", "JAVA_VERSION="+recipe.Java, "--build-arg", "APP_VERSION="+version)
	started = time.Now()
	defer e.reportBuildTool(env, "Docker", started)
	_, err = e.Run(ctx, e.Source, env, nil, append(append(args, common...), buildContext)...)
	return err
}

// buildSlot waits for one of the turns buildImages allows; call release when the compilation ends well. A failed
// one keeps its turn: the failure is about to cancel the others, and none must start in between.
func (e Engine) buildSlot(ctx context.Context) (release func(), err error) {
	if e.buildSlots == nil {
		return func() {}, nil
	}
	select {
	case e.buildSlots <- struct{}{}:
		return func() { <-e.buildSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e Engine) reportBuildTool(env map[string]string, tool string, started time.Time) {
	e.report(fmt.Sprintf("Build tool: %s (%s) took %s", env["GITSI_DEVSTACK_COMPONENT"], tool, time.Since(started).Round(time.Millisecond)))
}

// resolveJDK selects the recipe's JDK in env (JDK_<version>, falling back to the account's own) and returns its folder, "" if
// none is configured.
func resolveJDK(version string, env map[string]string) string {
	jdkVar := "JDK_" + version
	jdk := env[jdkVar]
	if jdk == "" {
		jdk = os.Getenv(jdkVar)
	}
	if jdk != "" {
		env["JAVA_HOME"] = jdk
		env["PATH"] = filepath.Join(jdk, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	return jdk
}

// mavenCommand selects the recipe's JDK in env and returns the command line for the goals.
func mavenCommand(recipe MavenImage, env map[string]string, goals ...string) []string {
	resolveJDK(recipe.Java, env)
	args := append([]string{"mvn", "-B"}, goals...)
	if !recipe.Format {
		args = append(args, "-Dfmt.skip=true")
	}
	if runtime.GOOS == "windows" {
		args = append([]string{"cmd.exe", "/d", "/c"}, args...)
	}
	return args
}

var jarVersion = regexp.MustCompile(`-(\d[\w.\-]*)\.jar$`)

func latestJar(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var latest string
	var modified time.Time
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".jar") ||
			strings.HasSuffix(name, "-plain.jar") || strings.HasSuffix(name, "-sources.jar") ||
			strings.HasSuffix(name, "-javadoc.jar") || strings.HasSuffix(name, "-tests.jar") || strings.HasSuffix(name, "-test-sources.jar") || strings.HasSuffix(name, ".original.jar") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", err
		}
		if latest == "" || info.ModTime().After(modified) {
			latest, modified = name, info.ModTime()
		}
	}
	if latest == "" {
		return "", errors.New("maven did not produce an application JAR")
	}
	return filepath.Join(dir, latest), nil
}

func stageJar(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
