package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

// DockerNetwork specifies a bridge and optional IPv4 allocation bounds.
type DockerNetwork struct {
	Name     string `json:"name"`
	Subnet   string `json:"subnet,omitempty"`
	IPRange  string `json:"ip_range,omitempty"`
	Internal bool   `json:"internal,omitempty"`
}

func (n DockerNetwork) validate() error {
	if !namePattern.MatchString(n.Name) {
		return errors.New("network setup requires a valid Docker network name")
	}
	if n.Subnet == "" && n.IPRange == "" {
		return nil
	}
	subnet, err := netip.ParsePrefix(n.Subnet)
	if err != nil || !subnet.Addr().Is4() || subnet != subnet.Masked() {
		return fmt.Errorf("network %s requires a canonical IPv4 subnet", n.Name)
	}
	if n.IPRange != "" {
		allocation, err := netip.ParsePrefix(n.IPRange)
		if err != nil || allocation != allocation.Masked() || allocation.Bits() < subnet.Bits() || !subnet.Contains(allocation.Addr()) {
			return fmt.Errorf("network %s IP range must be contained in its subnet", n.Name)
		}
	}
	return nil
}

func (e Engine) ensureNetwork(ctx context.Context, n DockerNetwork) error {
	raw, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "network", "inspect", "--format", "{{json .}}", n.Name)...)
	if err == nil {
		var actual struct {
			Driver   string
			Internal bool
			IPAM     struct {
				Config []struct{ Subnet, IPRange string }
			}
		}
		if json.Unmarshal(raw, &actual) != nil || actual.Driver != "bridge" || actual.Internal != n.Internal {
			return fmt.Errorf("Docker network %s has incompatible settings", n.Name)
		}
		if n.Subnet == "" {
			return nil
		}
		for _, ip := range actual.IPAM.Config {
			if ip.Subnet == n.Subnet && ip.IPRange == n.IPRange {
				return nil
			}
		}
		return fmt.Errorf("Docker network %s has incompatible IPAM settings", n.Name)
	}
	args := append(e.docker(), "network", "create", "--driver", "bridge")
	if n.Internal {
		args = append(args, "--internal")
	}
	if n.Subnet != "" {
		args = append(args, "--subnet", n.Subnet)
	}
	if n.IPRange != "" {
		args = append(args, "--ip-range", n.IPRange)
	}
	if _, err := e.Run(ctx, e.Source, nil, nil, append(args, n.Name)...); err != nil {
		return fmt.Errorf("create Docker network %s: %w", n.Name, err)
	}
	return nil
}

// GatewayCompose prepares a reusable gateway container from a project Compose file.
type GatewayCompose struct {
	File      string        `json:"file"`
	Project   string        `json:"project"`
	Service   string        `json:"service"`
	Image     string        `json:"image"`
	ImageVar  string        `json:"image_var"`
	SourceVar string        `json:"source_var,omitempty"`
	Network   DockerNetwork `json:"network"`
}

func (g GatewayCompose) validate() error {
	if !relative(g.File) || !namePattern.MatchString(g.Project) || !namePattern.MatchString(g.Service) ||
		g.Image == "" || !variablePattern.MatchString(g.ImageVar) || g.SourceVar != "" && !variablePattern.MatchString(g.SourceVar) {
		return errors.New("gateway_compose requires a file, Compose project, service, image and image variable")
	}
	if !g.Network.Internal {
		return errors.New("gateway_compose requires a private Docker network")
	}
	return g.Network.validate()
}

// EnsureGateway starts the existing named container or prepares a new gateway.
func (e Engine) EnsureGateway(ctx context.Context) error {
	routing := e.Manifest.Routing
	if routing == nil || routing.Gateway == "" {
		return errors.New("the manifest has no project gateway container")
	}
	if routing.GatewayCompose == nil {
		if routing.GatewayStep == nil {
			return errors.New("the project gateway container is unavailable")
		}
		return e.RunSetup(ctx, *routing.GatewayStep)
	}
	if err := e.LoadPrivate(); err != nil {
		return err
	}
	release, err := lock(filepath.Join(e.Work, "gateway-bootstrap"))
	if err != nil {
		return err
	}
	defer release()
	if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "container", "inspect", routing.Gateway)...); err == nil {
		_, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "container", "start", routing.Gateway)...)
		return err
	}
	g := *routing.GatewayCompose
	image, err := e.gatewayImage(ctx, g)
	if err != nil {
		return err
	}
	if err := e.ensureNetwork(ctx, g.Network); err != nil {
		return err
	}
	args := append(e.docker(), "compose", "-p", g.Project, "-f", filepath.Join(e.Source, g.File),
		"up", "-d", "--no-deps", "--no-recreate", "--no-build", "--pull", "never", g.Service)
	_, err = e.Run(ctx, e.Source, map[string]string{g.ImageVar: image}, nil, args...)
	return err
}

func (e Engine) gatewayImage(ctx context.Context, g GatewayCompose) (string, error) {
	value := func(name string) string {
		if v, set := e.Private[name]; set {
			return v
		}
		return os.Getenv(name)
	}
	requested := value(g.ImageVar)
	image := requested
	if image == "" {
		image = g.Image
	}
	if strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\r\n") {
		return "", fmt.Errorf("invalid Docker image in %s", g.ImageVar)
	}
	if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", image)...); err == nil {
		return image, nil
	}
	if source := value(g.SourceVar); source != "" {
		if !filepath.IsAbs(source) {
			return "", fmt.Errorf("%s must name an absolute path to a Gitsi checkout on the hub", g.SourceVar)
		}
		_, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "build", "-t", image, "-f", filepath.Join(source, "examples", "gateway", "Dockerfile"), source)...)
		return image, err
	}
	if requested != "" {
		_, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "pull", image)...)
		return image, err
	}
	return "", fmt.Errorf("install the gateway image or set %s to a published image", g.ImageVar)
}

func (e Engine) attachProxy(ctx context.Context, component, network string) error {
	c := e.Manifest.Components[component]
	args := append(e.docker(), "ps", "-q", "--filter", "label=com.docker.compose.project="+e.composeProject(c.Group),
		"--filter", "label=com.docker.compose.service="+c.Service)
	raw, err := e.Run(ctx, e.Source, nil, nil, args...)
	ids := strings.Fields(string(raw))
	if err != nil || len(ids) != 1 {
		return errors.New("cannot locate the running Compose proxy")
	}
	raw, err = e.Run(ctx, e.Source, nil, nil, append(e.docker(), "inspect", "--format", "{{json .NetworkSettings.Networks}}", ids[0])...)
	attached := map[string]json.RawMessage{}
	if err != nil || json.Unmarshal(raw, &attached) != nil {
		return errors.New("cannot inspect the Compose proxy networks")
	}
	if _, ok := attached[network]; ok {
		return nil
	}
	_, err = e.Run(ctx, e.Source, nil, nil, append(e.docker(), "network", "connect", network, ids[0])...)
	return err
}
