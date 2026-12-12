package devstack

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// RouteRow is what one name resolves to from inside one container that consumes a remote destination.
type RouteRow struct {
	Destination string `json:"destination"`
	Consumer    string `json:"consumer"`
	Name        string `json:"name"`
	Resolves    string `json:"resolves"` // the address, "no", or "cannot tell: <why>"
}

// LiveRoutes asks, for every remote destination of the applied selection and each of its consumers, whether the names the
// consumer must use to reach the gateway resolve from inside its running container. It only runs `getent hosts` there. Load the
// private values first; e.Manifest must be the applied manifest.
func (e Engine) LiveRoutes(ctx context.Context, applied Plan) []RouteRow {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var rows []RouteRow
	for _, item := range applied.Components {
		if item.Kind != "remote" {
			continue
		}
		names := e.gatewayNames(item.Name)
		for _, consumer := range item.Consumers {
			c, ok := e.Manifest.Components[consumer]
			if !ok || c.Group == "" {
				continue
			}
			id, err := e.compose(ctx, c, "ps", "-q", c.Service)
			container := strings.TrimSpace(string(id))
			for _, name := range names {
				row := RouteRow{Destination: item.Name, Consumer: consumer, Name: name}
				switch {
				case err != nil || container == "":
					row.Resolves = "cannot tell: the consumer is not running"
				default:
					out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "exec", strings.Fields(container)[0], "getent", "hosts", name)...)
					if fields := strings.Fields(string(out)); err == nil && len(fields) > 0 {
						row.Resolves = fields[0]
					} else if err != nil && strings.Contains(err.Error(), "executable file not found") {
						row.Resolves = "cannot tell: the image has no getent"
					} else {
						row.Resolves = "no"
					}
				}
				rows = append(rows, row)
			}
		}
	}
	return rows
}

// DestinationRow is an in-stack destination (a virtual one a service backs locally) and whether that backing is in the
// applied selection. With the backing pulled in, a consumer reaches it; without it the stack is healthy but calls fail.
type DestinationRow struct {
	Destination string `json:"destination"`
	ServedBy    string `json:"served_by"`
	Selected    bool   `json:"selected"`
}

// InStackDestinations lists the served_by destinations of the applied selection with their backing status. It does no I/O.
func (e Engine) InStackDestinations(applied Plan) []DestinationRow {
	var rows []DestinationRow
	for _, item := range applied.Components {
		served := e.Manifest.Components[item.Name].ServedBy
		if item.Kind != "virtual" || served == "" {
			continue
		}
		selected := slices.ContainsFunc(applied.Components, func(p Planned) bool { return p.Name == served && p.Compose != "" })
		rows = append(rows, DestinationRow{Destination: item.Name, ServedBy: served, Selected: selected})
	}
	return rows
}

func (d DestinationRow) String() string {
	status := "NOT selected — declare it or select the backing"
	if d.Selected {
		status = "selected"
	}
	return fmt.Sprintf("%s served by %s: %s", d.Destination, d.ServedBy, status)
}

// gatewayNames are the names a consumer uses to reach the gateway for a destination: the gateway's host name, its proxy alias,
// and the route's TLS name when the route shares a port by name.
func (e Engine) gatewayNames(destination string) []string {
	r := e.Manifest.Routing
	if r == nil {
		return nil
	}
	var names []string
	add := func(name string) {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	add(r.Address)
	add(r.Proxy)
	route := r.Routes[destination]
	if route.TLSNameVar != "" {
		name := e.Private[route.TLSNameVar]
		if name == "" {
			name = os.Getenv(route.TLSNameVar)
		}
		add(name)
	}
	return names
}

func (r RouteRow) String() string {
	return fmt.Sprintf("%s <- %s: %s = %s", r.Destination, r.Consumer, r.Name, r.Resolves)
}
