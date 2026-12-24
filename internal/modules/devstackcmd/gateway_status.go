package devstackcmd

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

// gatewayListener is what the hub's gateway says of a destination's listener: whether an edge serves it, which, and since or
// until when.
type gatewayListener struct {
	Ready      bool       `json:"edge_ready"`
	Edge       string     `json:"edge"`
	EdgeName   string     `json:"edge_name"`
	Since      *time.Time `json:"since"`
	LastServed *time.Time `json:"last_served"`
	Error      string     `json:"error"` // why nothing listens on its port
}

// portTaken starts the state of a destination whose port the gateway could not open: no edge can solve that.
const portTaken = "nothing listens on its port of the hub: "

// state is the line status, doctor and routes show for the destination: the same for all three, from the same answer.
func (l gatewayListener) state(now time.Time) string {
	edge := l.who()
	switch {
	case l.Error != "":
		return portTaken + l.Error
	case l.Ready && l.Since != nil:
		return servedBy + edge + " since " + when(*l.Since, now)
	case l.Ready:
		return servedBy + edge
	case l.LastServed != nil:
		return "no edge serves it; " + edge + " served it until " + when(*l.LastServed, now)
	}
	return "no edge serves it (expected from " + edge + ")"
}

// who names the edge for a person: the machine it declared, else its id.
func (l gatewayListener) who() string {
	switch {
	case l.EdgeName != "":
		return l.EdgeName
	case l.Edge != "":
		return l.Edge
	}
	return "an edge"
}

// when is a time of the hub's gateway as the user reads it: the hour today, the date otherwise.
func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("2006-01-02 15:04")
}

// observeGateway says who serves each destination of the applied selection, and warns of a gateway container left on another gitsi.
func observeGateway(ctx context.Context, e devstack.Engine, s devstack.State) (map[string]string, string) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	e.Source = s.Source
	manifest, err := devstack.Read(ctx, e.Run, filepath.Join(e.Source, "devstack.yml"))
	var listeners map[string]gatewayListener
	var old string
	if err == nil {
		e.Manifest = manifest
		var raw json.RawMessage
		raw, err = hubGateway(ctx, e, gateway.Command{Verb: "listener", Action: "list"})
		if err == nil {
			err = json.Unmarshal(raw, &listeners)
		}
		if status, statusErr := hubGateway(ctx, e, gateway.Command{Verb: "status"}); statusErr == nil {
			old = oldGateway(manifest.Routing, status)
		}
	}
	result := map[string]string{}
	now := time.Now()
	for _, item := range s.Applied.Components {
		if item.Kind != "remote" {
			continue
		}
		if err != nil {
			result[item.Name] = "hub gateway unavailable"
			continue
		}
		result[item.Name] = listeners[gateway.DevstackListenerName(s.Applied.Project, item.Name)].state(now)
	}
	return result, old
}

// blocked is the warning for the destinations whose port on the hub is taken, with the reason of each. Empty when there is none.
func blocked(destinations map[string]string) string {
	var taken []string
	for name, status := range destinations {
		if why, ok := strings.CutPrefix(status, portTaken); ok {
			taken = append(taken, name+" ("+why+")")
		}
	}
	if len(taken) == 0 {
		return ""
	}
	slices.Sort(taken)
	return "the hub's gateway could not open the port of " + strings.Join(taken, ", ") + ": stop what uses it on the hub and it opens by itself"
}

// disconnected is the warning for the remote destinations of the applied selection that no edge is answering right now: what
// the stack calls through them fails until an edge holds the gateway again. Empty when they all answer.
func disconnected(environment string, destinations map[string]string) string {
	var down []string
	for name, status := range destinations {
		if !available(status) && !strings.HasPrefix(status, portTaken) {
			down = append(down, name)
		}
	}
	if len(down) == 0 {
		return ""
	}
	slices.Sort(down)
	return "the edge gateway is not connected: " + strings.Join(down, ", ") + " cannot be reached from the stack; run `gitsi devstack connect --env " +
		environment + "` on the edge and leave that window open"
}

// gatewayFindings is disconnected for doctor, when the applied selection of this environment has remote destinations.
func gatewayFindings(ctx context.Context, e devstack.Engine) []devstack.Finding {
	s, err := e.Status()
	if err != nil || !hasRemote(s.Applied) || s.Applied.Environment != e.Env {
		return nil
	}
	var findings []devstack.Finding
	destinations, old := observeGateway(ctx, e, s)
	if message := disconnected(e.Env, destinations); message != "" {
		findings = append(findings, devstack.Finding{Side: "edge", Level: "warning", Subject: "gateway", Message: message})
	}
	if message := blocked(destinations); message != "" {
		findings = append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: "gateway", Message: message})
	}
	if old != "" {
		findings = append(findings, devstack.Finding{Side: "hub", Level: "warning", Subject: "gateway", Message: old})
	}
	return findings
}
