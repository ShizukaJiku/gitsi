package devstack

import ()

// Manifest is the versioned x-devstack extension in a YAML document.
type Manifest struct {
	Version      int                    `json:"version"`
	Project      string                 `json:"project"`
	Mode         string                 `json:"mode"`
	Files        []string               `json:"files"`
	Compose      map[string]Group       `json:"compose"`
	Repositories map[string]Repository  `json:"repositories"`
	Components   map[string]Component   `json:"components"`
	Environments map[string]Environment `json:"environments"`
	Selections   map[string][]string    `json:"selections"`
	Conflicts    [][]string             `json:"conflicts"`
	Setup        []Step                 `json:"setup"`
	Routing      *Routing               `json:"routing"`
	Dependencies map[string]Dependency  `json:"dependencies,omitempty"`
	Trust        *Trust                 `json:"trust,omitempty"`
	// Always lists components that every selection includes (observability, for example), so no component repeats them.
	Always []string `json:"always,omitempty"`
	// FailurePatterns are the log lines that explain why a service of this project failed, best first.
	FailurePatterns []string `json:"failure_patterns,omitempty"`
	// Parallel, when set, starts services without waiting for the ones they require, at most this many at a time.
	Parallel int `json:"parallel,omitempty"`
}

// Group keeps Compose files relative to their original project directory.
type Group struct {
	Files  []string `json:"files"`
	Values []string `json:"values"`
	Name   string   `json:"name"`
}

// Repository identifies a branch at a Git origin or a colocated local clone.
type Repository struct {
	Origin string `json:"origin"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
}

// Component declares a runtime service, a job, or a logical dependency.
type Component struct {
	Group    string   `json:"group"`
	Service  string   `json:"service"`
	Kind     string   `json:"kind"`
	Image    string   `json:"image"`
	Repo     string   `json:"repo"`
	Build    *Build   `json:"build"`
	Requires []string `json:"requires"`
	Uses     []string `json:"uses"`
	// StartsAfter are the required services this one cannot start without: what Parallel still waits for.
	StartsAfter []string `json:"starts_after,omitempty"`
	Labels      []string `json:"labels"`
	Required    []string `json:"required"`
	// Reads are files of the repository whose ${NAME} without a default must reach the container (undeclaredReads).
	Reads []string `json:"reads,omitempty"`
	Debug string   `json:"debug,omitempty"`
	// ServedBy names the runtime component that answers a virtual destination locally. Selecting a consumer then pulls it in,
	// the same way requiring a dependency's local backing does; it has no effect while the destination is a remote target.
	ServedBy string `json:"served_by,omitempty"`
}

// Build lists the tools and input paths for a project-owned image builder.
type Build struct {
	Command []string     `json:"command"`
	Inputs  []string     `json:"inputs"`
	Tools   []string     `json:"tools"`
	Env     []string     `json:"env,omitempty"` // environment names that affect the artifact
	Maven   *MavenImage  `json:"maven,omitempty"`
	Docker  *DockerImage `json:"docker,omitempty"`
}

type MavenImage struct {
	Dockerfile string `json:"dockerfile"`
	Java       string `json:"java"`
	Format     bool   `json:"format,omitempty"`
	// SkipTestCompile builds with -Dmaven.test.skip=true (the test sources are not even compiled) instead of -DskipTests. It
	// fails the build of a module whose jar is needed by another one's tests, so it is opt-in.
	SkipTestCompile bool `json:"skip_test_compile,omitempty"`
}

type DockerImage struct {
	Dockerfile string            `json:"dockerfile"`
	Assets     string            `json:"assets,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
}

// Environment selects overrides, machine-owned values and remote destinations.
type Environment struct {
	Values    []string            `json:"values"`
	Overrides map[string][]string `json:"overrides"`
	Private   string              `json:"private"`
	Variables map[string]string   `json:"variables"`
	Required  map[string][]string `json:"required"`
	Targets   map[string]Target   `json:"targets"`
	// Extends makes this environment start from another one (values, private file, overrides, variables, required keys and
	// targets); what this one declares is added or replaces it per key. Local names the base's targets that are NOT remote here:
	// the component runs from the Compose files again. Both are resolved right after decoding and cleared.
	Extends string   `json:"extends,omitempty"`
	Local   []string `json:"local,omitempty"`
}

// Target describes a remote dependency. Its address stays in an edge variable.
type Target struct {
	AddressVar string       `json:"address_var"`
	Port       int          `json:"port"`
	Network    string       `json:"network"`
	Protocol   string       `json:"protocol,omitempty"`
	Consumers  []string     `json:"consumers"`
	Check      *TargetCheck `json:"check,omitempty"`
	// Provider makes the edge answer this target itself, on its loopback address, instead of dialing one. "azd-token" is built
	// in (access tokens from the edge's `azd auth token`); any other name is a command the edge owner defined on the edge
	// (`gitsi provider add`): the manifest only names it.
	Provider string `json:"provider,omitempty"`
	// Needs are the values (plain {KEY} placeholders of a dependency's env) the consumers must have: derived, never typed.
	Needs []string `json:"needs,omitempty"`
	// Bindings is what each consumer sees in its Compose service while this target is remote (from a dependency), by component.
	Bindings map[string]Binding `json:"bindings,omitempty"`
	// Env is what the components that require this target see in their environment while it is remote (from a dependency).
	Env map[string]string `json:"env,omitempty"`
	// Help describes, per value the user must set, what to put in it (from the dependency's keys and the address variable).
	Help map[string]string `json:"help,omitempty"`
}

// Step is a project command with an optional successful existence check.
type Step struct {
	Command []string       `json:"command"`
	Check   []string       `json:"check"`
	Tools   []string       `json:"tools"`
	Network *DockerNetwork `json:"network,omitempty"`
}

// Routing defines generated Nginx stream routes and an optional gateway container.
type Routing struct {
	Proxy          string           `json:"proxy"`
	Gateway        string           `json:"gateway"`
	GatewayStep    *Step            `json:"gateway_step"`
	GatewayCompose *GatewayCompose  `json:"gateway_compose,omitempty"`
	Connect        *Step            `json:"connect"`
	ConnectNetwork string           `json:"connect_network,omitempty"`
	Address        string           `json:"address"`
	Routes         map[string]Route `json:"routes"`
}

// Route maps a proxy port to a local endpoint or a private gateway listener.
type Route struct {
	Local      string `json:"local"`
	Listen     int    `json:"listen"`
	Remote     string `json:"remote"`
	TLSNameVar string `json:"tls_name_var"`
}
