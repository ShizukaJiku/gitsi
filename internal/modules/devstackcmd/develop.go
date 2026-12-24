package devstackcmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

func developmentCommands() []module.Command {
	commands := []module.Command{{Group: "devstack", Name: "projects", JSON: true, Summary: "List registered and applied devstacks on the hub", Roles: module.Hub, Run: listProjects}}
	for _, def := range []struct{ name, summary string }{
		{"debug", "Build the working copy and replace its service with a JVM debugger"},
		{"deploy", "Build the working copy and replace its service, without pushing the branch"},
		{"undo", "Restore the previous deployment of the selected service"},
		{"follow", "Deploy the latest mirror revision and resume automatic updates"},
		{"test", "Run the Maven tests of the working copy; deploys nothing"},
	} {
		flags := []string{"-project", "-service"}
		if def.name == "debug" {
			flags = append(flags, "-port", "-idea", "-no-tunnel")
		}
		if buildsSource(def.name) || def.name == "follow" {
			flags = append(flags, "-via", "-no-proxy")
		}
		if def.name == "test" {
			flags = append(flags, "-test")
		}
		roles, feature := module.Both, policy.Exec
		if def.name == "test" {
			roles, feature = module.Hub, ""
		}
		commands = append(commands, module.Command{Group: "devstack", Name: def.name, Summary: def.summary, JSON: def.name != "test", Roles: roles, Feature: feature, NeedsHub: true, Flags: flags,
			Run: func(ctx context.Context, env *module.Env, args []string) error {
				return develop(ctx, env, def.name, args)
			}})
	}
	return commands
}

type appliedProject struct {
	Name        string   `json:"project"`
	Environment string   `json:"environment,omitempty"`
	Requested   []string `json:"requested,omitempty"`
	Registered  string   `json:"registration,omitempty"`
	work        string
	plan        *devstack.Plan
}

func loadedProjects(env *module.Env) ([]appliedProject, error) {
	root, err := workspace(env, "", true)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return []appliedProject{}, nil
	}
	if err != nil {
		return nil, err
	}
	projects := []appliedProject{}
	for _, dir := range entries {
		if !dir.IsDir() || !projectName.MatchString(dir.Name()) {
			continue
		}
		work := filepath.Join(root, dir.Name())
		s, err := (devstack.Engine{Work: work}).Status()
		if err != nil {
			return nil, err
		}
		info, _, err := devstack.RegisteredProject(work, "")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if info.Digest == "" && s.Applied == nil {
			continue
		}
		project := appliedProject{Name: dir.Name(), Registered: info.Digest, work: work, plan: s.Applied}
		if s.Applied != nil {
			project.Environment, project.Requested = s.Applied.Environment, s.Applied.Requested
		}
		projects = append(projects, project)
	}
	return projects, nil
}

// projectOperand is a project as `devstack projects` writes it: name, or name (env).
var projectOperand = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]*)(?: \(([a-z0-9][a-z0-9_-]*)\))?$`)

// projectHint explains an operand that names a project: the command to use, or nil when the hub knows no such project.
func projectHint(ctx context.Context, env *module.Env, pos []string, command string, profiles bool) error {
	found := projectOperand.FindStringSubmatch(strings.Join(pos, " "))
	if found == nil {
		return nil
	}
	name, profile := found[1], found[2]
	if env.Config.Role == config.RoleHub {
		projects, err := loadedProjects(env)
		i := slices.IndexFunc(projects, func(p appliedProject) bool { return p.Name == name })
		if err != nil || i < 0 {
			return nil
		}
		profile = projects[i].Environment
	} else {
		if env.Transport == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var info devstack.Registration
		if remote(ctx, env, request{Verb: "registered", Project: name}, &info) != nil {
			return nil
		}
	}
	suggested := "gitsi devstack " + command + " --project " + name
	if profiles {
		if profile == "" || profile == "registered" {
			profile = "<env>"
		}
		suggested += " --env " + profile
	}
	return fmt.Errorf("%s is a devstack project: %s", name, suggested)
}

func listProjects(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack projects", env.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: gitsi devstack projects")
	}
	projects, err := loadedProjects(env)
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(projects)
	}
	if len(projects) == 0 {
		fmt.Fprintln(env.Stdout, "No registered or applied devstack projects.")
	}
	for _, project := range projects {
		if project.plan == nil {
			fmt.Fprintf(env.Stdout, "%s (registered)\n", project.Name)
			continue
		}
		fmt.Fprintf(env.Stdout, "%s (%s)  %s\n", project.Name, project.Environment, strings.Join(project.Requested, ", "))
	}
	return nil
}

func repoContext(ctx context.Context) (string, map[string]bool, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", nil, err
	}
	root, err := devstack.Exec(ctx, cwd, nil, nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, errors.New("run from the service repository")
	}
	dir := filepath.Clean(strings.TrimSpace(string(root)))
	names := map[string]bool{strings.ToLower(filepath.Base(dir)): true}
	if raw, err := devstack.Exec(ctx, dir, nil, nil, "git", "config", "--local", "--get", "gitsi.devstackRepo"); err == nil {
		if name := strings.TrimSpace(string(raw)); projectName.MatchString(name) {
			names[name] = true
		}
	}
	out, err := devstack.Exec(ctx, dir, nil, nil, "git", "config", "--get-regexp", "^remote\\..*\\.url$")
	if err == nil {
		for line := range strings.SplitSeq(string(out), "\n") {
			_, url, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			repo := strings.TrimSuffix(filepath.Base(filepath.ToSlash(strings.TrimRight(url, "/\\"))), ".git")
			names[strings.ToLower(repo)] = true
		}
	}
	return dir, names, nil
}

type serviceMatch struct {
	project appliedProject
	item    devstack.Planned
}

var runDevelopment = func(ctx context.Context, engine devstack.Engine, request devstack.Development) (devstack.State, error) {
	return engine.Develop(ctx, request)
}

// matchServices lists the applied services (of project and named service when given) built from one of the repository names.
func matchServices(projects []appliedProject, project, service string, repos map[string]bool, fromRepo bool) []serviceMatch {
	var matches []serviceMatch
	for _, p := range projects {
		if p.plan == nil || project != "" && project != p.Name {
			continue
		}
		for _, item := range p.plan.Components {
			if item.Kind != "service" || item.Repo == "" || service != "" && service != item.Name {
				continue
			}
			if !fromRepo || repos[strings.ToLower(item.Repo)] {
				matches = append(matches, serviceMatch{p, item})
			}
		}
	}
	return matches
}

func develop(ctx context.Context, env *module.Env, action string, args []string) error {
	fs := module.NewFlagSet("devstack "+action, env.Stderr)
	project := fs.String("project", "", "select an applied devstack")
	service := fs.String("service", "", "select a component in the devstack")
	var port int
	var idea, noProxy, noTunnel bool
	var filter, via string
	if buildsSource(action) || action == "follow" {
		fs.StringVar(&via, "via", "", "edge whose build proxy the hub's build uses (default: the only one open)")
		fs.BoolVar(&noProxy, "no-proxy", false, "build without a proxy from an edge")
	}
	if action == "test" {
		fs.StringVar(&filter, "test", "", "run only these tests (Surefire pattern, e.g. FooTest#bar)")
	}
	if action == "debug" {
		fs.IntVar(&port, "port", 0, "debugger loopback port (default automatic)")
		fs.BoolVar(&idea, "idea", true, "write an IntelliJ configuration (automatic if .idea exists)")
		fs.BoolVar(&noTunnel, "no-tunnel", false, "from an edge, do not open the tunnel to the debugger")
	}
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if hint := projectHint(ctx, env, pos, action, false); hint != nil {
		return hint
	}
	if len(pos) != 0 || *project != "" && !projectName.MatchString(*project) {
		return fmt.Errorf("usage: gitsi devstack %s [--project name] [--service component]", action)
	}
	if env.Config.Role != config.RoleHub {
		if action == "test" {
			return errors.New("gitsi devstack test runs on the hub")
		}
		return edgeDevelop(ctx, env, action, developOptions{project: *project, service: *service, port: port, via: via, noProxy: noProxy,
			noTunnel: noTunnel, idea: idea, explicitIdea: explicitIdea(fs)})
	}
	fromRepo := buildsSource(action) || action == "test" || *project == "" || *service == ""
	dir, repos := "", map[string]bool{}
	if fromRepo {
		dir, repos, err = repoContext(ctx)
		if err != nil {
			return err
		}
	}
	projects, err := loadedProjects(env)
	if err != nil {
		return err
	}
	matches := matchServices(projects, *project, *service, repos, fromRepo)
	chosen, err := chooseService(env, matches)
	if err != nil {
		return err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	e := devstack.Engine{Work: chosen.project.work, Run: devstack.ExecOn("hub"), DockerContext: "default", Gateway: hubGateway, Bridge: filepath.FromSlash(lay.Repos)}
	if (buildsSource(action) || action == "follow") && !noProxy {
		if e.Proxy, err = hubProxy(machines.Of(env.Config).Name(via)); err != nil {
			return err
		}
	}
	if action == "test" {
		return runTests(ctx, env, e, chosen.item.Name, dir, filter)
	}
	report, stop := env.Progress().Track(fmt.Sprintf("Preparing devstack %s for %s", action, chosen.item.Name))
	defer stop()
	e.Progress = report
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	s, err := runDevelopment(bound, e, devstack.Development{
		Action: action, Service: chosen.item.Name, Repository: chosen.item.Repo, Worktree: dir, Port: port,
	})
	stop()
	if err != nil {
		return err
	}
	version := s.Applied.ServiceSource(chosen.item)
	var runConfig string
	if version.DebugPort != 0 {
		runConfig = ideaConfig(env, dir, chosen.project.Name, chosen.item.Name, version.DebugPort, idea, explicitIdea(fs))
	}
	if env.JSON {
		return env.PrintJSON(struct {
			Project     string                  `json:"project"`
			Environment string                  `json:"environment"`
			Service     string                  `json:"service"`
			Version     devstack.ServiceVersion `json:"version"`
			IDEConfig   string                  `json:"idea_config,omitempty"`
		}{chosen.project.Name, s.Applied.Environment, chosen.item.Name, version, runConfig})
	}
	fmt.Fprintf(env.Stdout, "%s/%s (%s) %s @ %s\n", chosen.project.Name, chosen.item.Name, s.Applied.Environment, version.Branch, version.Commit)
	if version.DebugPort != 0 {
		fmt.Fprintf(env.Stdout, "JVM debugger at 127.0.0.1:%d\n", version.DebugPort)
	}
	if runConfig != "" {
		fmt.Fprintln(env.Stdout, "IntelliJ Remote JVM Debug:", runConfig)
	}
	return nil
}

func runTests(ctx context.Context, env *module.Env, e devstack.Engine, service, dir, filter string) error {
	_, stop := env.Progress().Track("Testing " + service)
	defer stop()
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	report, err := e.Test(bound, service, dir, filter)
	stop()
	if env.JSON {
		return errors.Join(env.PrintJSON(report), err)
	}
	for _, line := range report.Summary {
		fmt.Fprintln(env.Stdout, line)
	}
	if err == nil {
		fmt.Fprintf(env.Stdout, "%s: tests passed (log: %s)\n", service, report.Log)
	}
	return err
}

func chooseService(env *module.Env, matches []serviceMatch) (serviceMatch, error) {
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		return serviceMatch{}, errors.New("no applied service matched this repository; see gitsi devstack projects")
	}
	labels := make([]string, len(matches))
	for i, match := range matches {
		labels[i] = fmt.Sprintf("%s/%s (%s)", match.project.Name, match.item.Name, match.project.Environment)
	}
	i, err := chooseOne(env, labels)
	if err != nil {
		return serviceMatch{}, err
	}
	return matches[i], nil
}

// chooseOne asks the user to pick one of the labels (a terminal is needed); without one it lists them and asks for the options.
func chooseOne(env *module.Env, labels []string) (int, error) {
	return chooseOneWithTerminalCheck(env, labels, isTerminal)
}

func chooseOneWithTerminalCheck(env *module.Env, labels []string, isTerminal func(*os.File) bool) (int, error) {
	in, interactive := env.Stdin.(*os.File)
	if !interactive || !isTerminal(in) || env.JSON {
		return 0, fmt.Errorf("select --project and --service: %s", strings.Join(labels, ", "))
	}
	for i, label := range labels {
		fmt.Fprintf(env.Stderr, "%d  %s\n", i+1, label)
	}
	fmt.Fprint(env.Stderr, "Select a service: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		return 0, err
	}
	index, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || index < 1 || index > len(labels) {
		return 0, errors.New("invalid service selection")
	}
	return index - 1, nil
}

func explicitIdea(fs *flag.FlagSet) bool {
	var explicit bool
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "idea" })
	return explicit
}

// ideaConfig writes the IntelliJ Remote JVM Debug configuration into dir when asked (--idea) or when dir is an IntelliJ project,
// and returns its path ("" when none was written; a failure is shown, not fatal).
func ideaConfig(env *module.Env, dir, project, service string, port int, idea, explicit bool) string {
	if !idea || dir == "" {
		return ""
	}
	info, statErr := os.Stat(filepath.Join(dir, ".idea"))
	if !explicit && (statErr != nil || !info.IsDir()) {
		return ""
	}
	file, err := writeIdeaAttach(dir, project, service, port)
	if err != nil {
		fmt.Fprintln(env.Stderr, err)
	}
	return file
}

const ideaMarker = "<!-- Generated by Gitsi devstack -->\n"

func writeIdeaAttach(worktree, project, service string, port int) (string, error) {
	dir := filepath.Join(worktree, ".idea", "runConfigurations")
	file := filepath.Join(dir, "Gitsi_"+project+"_"+service+".xml")
	data, err := os.ReadFile(file)
	if err == nil && !bytes.HasPrefix(data, []byte(ideaMarker)) {
		return "", fmt.Errorf("IntelliJ configuration %s already exists", file)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var title bytes.Buffer
	if err := xml.EscapeText(&title, []byte("Gitsi "+project+" "+service)); err != nil {
		return "", err
	}
	config := fmt.Sprintf(`%s<component name="ProjectRunConfigurationManager">
  <configuration default="false" name="%s" type="Remote">
    <option name="USE_SOCKET_TRANSPORT" value="true" />
    <option name="SERVER_MODE" value="false" />
    <option name="HOST" value="127.0.0.1" />
    <option name="PORT" value="%d" />
    <method v="2" />
  </configuration>
</component>
`, ideaMarker, title.String(), port)
	if err := fsx.WriteFileAtomic(file, []byte(config), 0o600); err != nil {
		return "", err
	}
	return file, nil
}
