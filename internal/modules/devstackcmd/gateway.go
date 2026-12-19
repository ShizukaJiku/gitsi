package devstackcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

type control func(context.Context, gateway.Command) (json.RawMessage, error)

type targetStatus struct {
	Target struct {
		Address  string
		Consumer string
	}
	Revision uint64
}

type edgeGateway struct {
	watch      <-chan error
	call       control
	candidates map[string]*gateway.DevstackListener
}

type destination struct {
	component string
	name      string
	spec      devstack.Target
	address   string
}

func hasRemote(p *devstack.Plan) bool {
	return p != nil && slices.ContainsFunc(p.Components, func(item devstack.Planned) bool { return item.Kind == "remote" })
}

// servedBy starts the state of a destination an edge serves now; any other state means the stack cannot reach it.
const servedBy = "served by "

// available reports whether a destination state from observeGateway is one an edge serves now.
func available(status string) bool { return strings.HasPrefix(status, servedBy) }

// providerHandler answers for a target the edge serves itself: azd-token is built in, any other name must be a command the
// edge owner defined here. The hub never supplies the command, only the name.
func providerHandler(env *module.Env, name string) (http.Handler, error) {
	if name == "azd-token" {
		return audited(env, name, gateway.TokenHandler(gateway.AzdToken)), nil
	}
	argv, ok := env.Config.Providers[name]
	if !ok || len(argv) == 0 {
		return nil, fmt.Errorf("this edge has no provider %q: add it with `gitsi provider add %s -- <command> [args...]`", name, name)
	}
	if _, err := exec.LookPath(argv[0]); err != nil {
		return nil, fmt.Errorf("the command of provider %q is not available on this edge: %w", name, err)
	}
	return audited(env, name, gateway.CommandHandler(argv)), nil
}

// audited records every request a provider answers: who was asked, for what and how it went, never the answer.
func audited(env *module.Env, name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(answer, r)
		resource := r.URL.Query().Get("resource") // chosen by whoever asks: bounded
		_ = policy.Audit(env.Config.Policy, "devstack.provider",
			fmt.Sprintf("%s resource=%.200s status=%d", name, resource, answer.status))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
