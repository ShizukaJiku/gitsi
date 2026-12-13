package devstack

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerNetworkValidate(t *testing.T) {
	cases := []struct {
		name  string
		n     DockerNetwork
		valid bool
	}{
		{"name only", DockerNetwork{Name: "private"}, true},
		{"subnet", DockerNetwork{Name: "private", Subnet: "100.64.0.0/10"}, true},
		{"contained range", DockerNetwork{Name: "private", Subnet: "100.64.0.0/10", IPRange: "100.64.1.0/24"}, true},
		{"bad name", DockerNetwork{Name: "Bad Name"}, false},
		{"missing subnet", DockerNetwork{Name: "private", IPRange: "100.64.1.0/24"}, false},
		{"non canonical subnet", DockerNetwork{Name: "private", Subnet: "100.64.1.0/10"}, false},
		{"IPv6 subnet", DockerNetwork{Name: "private", Subnet: "fd00::/64"}, false},
		{"range outside", DockerNetwork{Name: "private", Subnet: "100.64.0.0/10", IPRange: "192.168.0.0/24"}, false},
		{"range broader", DockerNetwork{Name: "private", Subnet: "100.64.0.0/16", IPRange: "100.64.0.0/8"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.n.validate()
			if (err == nil) != tc.valid {
				t.Fatalf("validate()=%v", err)
			}
		})
	}
}

func TestGatewayComposeValidate(t *testing.T) {
	base := GatewayCompose{File: "compose.yml", Project: "hub", Service: "gateway", Image: "example/gateway:1", ImageVar: "GATEWAY_IMAGE", Network: DockerNetwork{Name: "private", Internal: true}}
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
	cases := []GatewayCompose{
		{File: "../compose.yml", Project: "hub", Service: "gateway", Image: "x", ImageVar: "IMAGE", Network: base.Network},
		{File: "compose.yml", Project: "Bad", Service: "gateway", Image: "x", ImageVar: "IMAGE", Network: base.Network},
		{File: "compose.yml", Project: "hub", Service: "gateway", Image: "x", ImageVar: "bad-name", Network: base.Network},
		{File: "compose.yml", Project: "hub", Service: "gateway", Image: "x", ImageVar: "IMAGE", SourceVar: "bad-name", Network: base.Network},
	}
	for i, g := range cases {
		if err := g.validate(); err == nil {
			t.Errorf("invalid case %d accepted", i)
		}
	}
	noPrivate := base
	noPrivate.Network.Internal = false
	if err := noPrivate.validate(); err == nil {
		t.Fatal("public network accepted")
	}
	badNetwork := base
	badNetwork.Network.Subnet = "bad"
	if err := badNetwork.validate(); err == nil {
		t.Fatal("bad subnet accepted")
	}
}

func TestEnsureNetwork(t *testing.T) {
	n := DockerNetwork{Name: "private", Subnet: "100.64.0.0/10", IPRange: "100.64.1.0/24", Internal: true}
	runFor := func(inspect string, inspectErr, createErr error) Engine {
		return Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), "inspect") {
				return []byte(inspect), inspectErr
			}
			return []byte("created"), createErr
		}}
	}
	good := `{"Driver":"bridge","Internal":true,"IPAM":{"Config":[{"Subnet":"100.64.0.0/10","IPRange":"100.64.1.0/24"}]}}`
	if err := runFor(good, nil, nil).ensureNetwork(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if err := runFor(`{"Driver":"bridge","Internal":true}`, nil, nil).ensureNetwork(t.Context(), DockerNetwork{Name: "private", Internal: true}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`not-json`, `{"Driver":"overlay","Internal":true}`, `{"Driver":"bridge","Internal":false}`, `{"Driver":"bridge","Internal":true,"IPAM":{"Config":[{"Subnet":"100.64.0.0/10"}]}}`} {
		if err := runFor(bad, nil, nil).ensureNetwork(t.Context(), n); err == nil {
			t.Errorf("accepted incompatible network %s", bad)
		}
	}
	if err := runFor("", errors.New("not found"), nil).ensureNetwork(t.Context(), n); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := runFor("", errors.New("not found"), errors.New("denied")).ensureNetwork(t.Context(), n); err == nil {
		t.Fatal("create failure ignored")
	}
}

func TestGatewayImage(t *testing.T) {
	g := GatewayCompose{Image: "example/gateway:1", ImageVar: "IMAGE", SourceVar: "SOURCE"}
	call := func(priv map[string]string, run func(...string) ([]byte, error)) (string, error) {
		e := Engine{Source: "/hub", Private: priv, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			return run(args...)
		}}
		return e.gatewayImage(t.Context(), g)
	}
	got, err := call(map[string]string{"IMAGE": "custom/gw:2"}, func(args ...string) ([]byte, error) { return []byte("id"), nil })
	if err != nil || got != "custom/gw:2" {
		t.Fatalf("existing image=%q,%v", got, err)
	}
	if _, err = call(map[string]string{}, func(args ...string) ([]byte, error) { return nil, errors.New("missing") }); err == nil {
		t.Fatal("missing default image was accepted")
	}
	if _, err := call(map[string]string{"IMAGE": "-bad"}, func(...string) ([]byte, error) { return nil, nil }); err == nil {
		t.Fatal("flag image accepted")
	}
	if _, err := call(map[string]string{"IMAGE": "bad image"}, func(...string) ([]byte, error) { return nil, nil }); err == nil {
		t.Fatal("space image accepted")
	}
	built := false
	source, err := filepath.Abs(filepath.Join(t.TempDir(), "checkout"))
	if err != nil {
		t.Fatal(err)
	}
	got, err = call(map[string]string{"SOURCE": source}, func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "build") {
			built = true
			return nil, nil
		}
		return nil, errors.New("missing")
	})
	if err != nil || !built || got != g.Image {
		t.Fatalf("build image=%q,%v built=%t", got, err, built)
	}
	if _, err := call(map[string]string{"SOURCE": "relative"}, func(args ...string) ([]byte, error) { return nil, errors.New("missing") }); err == nil {
		t.Fatal("relative source accepted")
	}
	if _, err := call(map[string]string{"IMAGE": "custom/gw:2"}, func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "pull") {
			return nil, errors.New("offline")
		}
		return nil, errors.New("missing")
	}); err == nil {
		t.Fatal("pull failure ignored")
	}
	if _, err := call(nil, func(...string) ([]byte, error) { return nil, errors.New("missing") }); err == nil {
		t.Fatal("missing image configuration accepted")
	}
}

func TestAttachProxy(t *testing.T) {
	runFor := func(ps string, psErr error, networks string, inspectErr, connectErr error) Engine {
		return Engine{Manifest: Manifest{Project: "hub", Compose: map[string]Group{"app": {}}, Components: map[string]Component{"proxy": {Group: "app", Service: "nginx"}}}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, " ps "):
				return []byte(ps), psErr
			case strings.Contains(joined, "inspect"):
				return []byte(networks), inspectErr
			default:
				return nil, connectErr
			}
		}}
	}
	if err := runFor("id1", nil, `{"private":{}}`, nil, nil).attachProxy(t.Context(), "proxy", "private"); err != nil {
		t.Fatal(err)
	}
	if err := runFor("id1", nil, `{}`, nil, nil).attachProxy(t.Context(), "proxy", "private"); err != nil {
		t.Fatal(err)
	}
	for _, e := range []Engine{runFor("", nil, `{}`, nil, nil), runFor("id1 id2", nil, `{}`, nil, nil), runFor("id1", errors.New("ps failed"), `{}`, nil, nil), runFor("id1", nil, `bad`, nil, nil), runFor("id1", nil, `{}`, errors.New("inspect failed"), nil), runFor("id1", nil, `{}`, nil, errors.New("connect failed"))} {
		if err := e.attachProxy(t.Context(), "proxy", "private"); err == nil {
			t.Error("invalid proxy operation succeeded")
		}
	}
}

func TestEnsureGateway(t *testing.T) {
	e := fixture(t)
	if err := e.EnsureGateway(t.Context()); err == nil {
		t.Fatal("missing routing accepted")
	}
	e.Manifest.Routing = &Routing{}
	if err := e.EnsureGateway(t.Context()); err == nil {
		t.Fatal("missing gateway accepted")
	}
	e.Manifest.Routing.Gateway = "gateway"
	if err := e.EnsureGateway(t.Context()); err == nil {
		t.Fatal("missing gateway definition accepted")
	}
	e.Manifest.Routing.GatewayStep = &Step{Command: []string{"true"}}
	if err := e.EnsureGateway(t.Context()); err != nil {
		t.Fatalf("gateway setup step: %v", err)
	}
	e.Manifest.Routing.GatewayCompose = &GatewayCompose{File: "gateway.yml", Project: "hub", Service: "gateway", Image: "example/gateway:1", ImageVar: "IMAGE", Network: DockerNetwork{Name: "private", Internal: true}}
	e.Manifest.Environments["local"] = Environment{Variables: map[string]string{"IMAGE": "example/gateway:1"}}
	calls := []string{}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		switch {
		case strings.Contains(joined, "container inspect"):
			return nil, errors.New("missing")
		case strings.Contains(joined, "image inspect"):
			return []byte("id"), nil
		case strings.Contains(joined, "network inspect"):
			return []byte(`{"Driver":"bridge","Internal":true}`), nil
		default:
			return nil, nil
		}
	}
	if err := e.EnsureGateway(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "compose -p hub") {
		t.Fatalf("compose not invoked: %v", calls)
	}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "container inspect") {
			return []byte("id"), nil
		}
		return nil, errors.New("start failed")
	}
	if err := e.EnsureGateway(t.Context()); err == nil || !strings.Contains(err.Error(), "start failed") {
		t.Fatalf("start error=%v", err)
	}
}
