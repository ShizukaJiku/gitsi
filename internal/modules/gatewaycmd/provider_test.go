package gatewaycmd

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

// The hub's containers reach a provider through the edge's session, and nothing else does: the edge opens no port for it, so
// the address it is named by may even belong to another program.
func TestAProviderIsReachedOnlyThroughTheSession(t *testing.T) {
	token := strings.Repeat("t", 64)
	taken := mirror(t, "another program") // listens on the address the target declares
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "from the provider") })
	hubOpts := gateway.Options{Directory: t.TempDir(), Control: testhome.FreeAddress()}
	edgeOpts := gateway.Options{Directory: t.TempDir(), Control: testhome.FreeAddress(), Edge: true, ID: "vpn", Token: token,
		Providers: map[string]http.Handler{taken: handler}}
	start(t, hubOpts, nil)
	call(t, hubOpts, gateway.Command{Verb: "edge", Action: "trust", Name: "vpn", Token: token})
	start(t, edgeOpts, func(ctx context.Context) (*hubclient.Conn, error) {
		return hubclient.Dial(ctx, sshFixture{hubOpts.Control}, gateway.Capability)
	})
	call(t, edgeOpts, gateway.Command{Verb: "target", Action: "add", Name: "svc", Address: taken, Consumer: "app"})
	call(t, edgeOpts, gateway.Command{Verb: "config", Action: "apply"})
	await(t, func() bool {
		status, err := gateway.Call(t.Context(), hubOpts, gateway.Command{Verb: "edge", Action: "show", Name: "vpn"})
		var edge struct{ Targets map[string]any }
		return err == nil && json.Unmarshal(status, &edge) == nil && edge.Targets["svc"] != nil
	})
	address := testhome.FreeAddress()
	_, portText, _ := net.SplitHostPort(address)
	port, _ := strconv.Atoi(portText)
	call(t, hubOpts, gateway.Command{Verb: "listener", Action: "add", Name: "svc", Port: port, Consumer: "app"})
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "svc", Profile: "local", Address: taken})
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "svc", Profile: "edge", Edge: "vpn", Target: "svc", Revision: 1})
	call(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	call(t, hubOpts, gateway.Command{Verb: "switch", Name: "svc", Profile: "edge"})

	for range 3 { // one in-memory connection per request, any number of them
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + address + "/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != "from the provider" {
			t.Fatalf("%q %v", body, err)
		}
	}
}
