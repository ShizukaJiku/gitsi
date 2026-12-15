package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// fakeAgent makes this test binary act as the agent `agent chat` starts: it asks for each address through the proxy it was given.
const fakeAgent = "GITSI_TEST_FAKE_AGENT"

func runFakeAgent(args []string) {
	fmt.Printf("args=%q no_proxy=%s node=%s\n", args, os.Getenv("NO_PROXY"), os.Getenv("NODE_USE_ENV_PROXY"))
	u, err := url.Parse(os.Getenv("HTTPS_PROXY"))
	if err != nil || u.Host == "" || os.Getenv("HTTP_PROXY") != u.String() {
		fmt.Println("no proxy:", err)
		os.Exit(99)
	}
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}, Timeout: 20 * time.Second}
	for _, a := range args {
		if !strings.HasPrefix(a, "http") {
			continue
		}
		resp, err := c.Get(a)
		if err != nil {
			fmt.Println(err)
			os.Exit(98)
		}
		resp.Body.Close()
		fmt.Println("status", resp.StatusCode)
	}
	os.Exit(5)
}

// chatEnv is an edge whose hub lists hosts.
func chatEnv(t *testing.T, hosts ...string) (*module.Env, *buffer, *buffer) {
	t.Helper()
	old := liveConfig
	liveConfig = func() (*config.Config, error) {
		cfg := config.Default()
		cfg.Policy.AllowEgress = true
		cfg.Agent.Hosts = hosts
		return cfg, nil
	}
	t.Cleanup(func() { liveConfig = old })
	henv, _, _ := hubEnv()
	h, caps := HubHandler(henv)
	out, errb := &buffer{}, &buffer{}
	return &module.Env{Config: config.Default(), Transport: &fakeSSH{handler: h, caps: caps}, Stdin: strings.NewReader(""), Stdout: out, Stderr: errb}, out, errb
}

func TestChatRunsTheAgentWithItsWayOut(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	listed := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	t.Setenv(fakeAgent, "1")
	t.Setenv("NO_PROXY", "intranet.example")
	t.Setenv("HTTPS_PROXY", "http://before:1")
	env, out, errb := chatEnv(t, "localhost")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl+C is the agent's: it must not end anything here
	err := chatCmd(ctx, env, []string{"--", os.Args[0], "-p", "two words", listed, server.URL, gone.URL})
	var exit *module.ExitError
	if !errors.As(err, &exit) || exit.Code != 5 {
		t.Fatalf("the agent's exit code must come back: %v\n%s%s", err, out, errb)
	}
	for _, want := range []string{`args=["-p" "two words" `, "no_proxy=localhost,127.0.0.1,::1,intranet.example node=1", "status 404\nstatus 404\nstatus 502\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	for _, want := range []string{"HTTPS_PROXY was already set", "could not reach 127.0.0.1", "gitsi agent host add 127.0.0.1"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("missing %q:\n%s", want, errb)
		}
	}
}

func TestChatNeedsAListAProgramAndAHubThatKnowsIt(t *testing.T) {
	env, _, _ := chatEnv(t)
	err := chatCmd(context.Background(), env, []string{os.Args[0]})
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.NotConfigured || !strings.Contains(fe.Hint, "gitsi agent host add") {
		t.Fatalf("empty list: %v", err)
	}
	if err := chatCmd(context.Background(), env, nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatal(err)
	}
	if err := chatCmd(context.Background(), env, []string{"gitsi-no-such-program"}); err == nil || env.Transport.(*fakeSSH).dials != 1 {
		t.Fatalf("a program that does not exist must fail before connecting: %v", err)
	}
	env.Transport = &fakeSSH{handler: handler{}}
	if fe, ok := fault.As(chatCmd(context.Background(), env, []string{os.Args[0]})); !ok || fe.Kind != fault.HubBinary {
		t.Fatal(fe)
	}
}

func TestHostEditsTheHubsList(t *testing.T) {
	env, _, _ := hubEnv()
	if err := env.Config.Update(func(c *config.Config) error { c.Agent.Hosts = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out := &buffer{}
		env.Stdout = out
		err := hostCmd(context.Background(), env, args)
		return out.String(), err
	}
	if out, err := run("ls"); err != nil || !strings.Contains(out, "gitsi agent host add claude") {
		t.Fatalf("%v %q", err, out)
	}
	if _, err := run("add", "claude", "*.Example.com", "claude"); err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(catalog["claude"]), "*.example.com")
	if hosts, err := egressHosts(); err != nil || !slices.Equal(hosts, want) {
		t.Fatalf("%v %v", hosts, err)
	}
	if out, err := run("add", "*.example.com"); err != nil || !strings.Contains(out, "Nothing to change") {
		t.Fatalf("%v %q", err, out)
	}
	if out, err := run("rm", "claude"); err != nil || !strings.Contains(out, "Removed: api.anthropic.com") {
		t.Fatalf("%v %q", err, out)
	}
	env.JSON = true
	out, err := run("ls")
	var list []string
	if err != nil || json.Unmarshal([]byte(out), &list) != nil || !slices.Equal(list, []string{"*.example.com"}) {
		t.Fatalf("%v %q", err, out)
	}
	for _, bad := range [][]string{{}, {"add"}, {"rm"}, {"ls", "x"}, {"other", "a.com"}, {"add", "ok.com", "https://a.com"}} {
		if _, err := run(bad...); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}

	// written by hand: it is not used, and it can be removed
	if err := env.Config.Update(func(c *config.Config) error { c.Agent.Hosts = []string{"https://x", "a.com"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := egressHosts(); err == nil || !strings.Contains(err.Error(), "agent.hosts") {
		t.Fatal(err)
	}
	if _, err := run("rm", "https://x", "a.com"); err != nil {
		t.Fatal(err)
	}
	if hosts, err := egressHosts(); err != nil || len(hosts) != 0 {
		t.Fatalf("%v %v", hosts, err)
	}
}

func TestCatalogIsValidAndWithoutOverlaps(t *testing.T) {
	seen := map[string]string{}
	for name, hosts := range catalog {
		for _, h := range hosts {
			if seen[h] != "" {
				t.Errorf("%s is in %s and %s: removing one would break the other", h, name, seen[h])
			}
			seen[h] = name
		}
	}
	old := liveConfig
	defer func() { liveConfig = old }()
	liveConfig = func() (*config.Config, error) {
		cfg := config.Default()
		cfg.Agent.Hosts = slices.Concat(catalog["claude"], catalog["codex"])
		return cfg, nil
	}
	if _, err := egressHosts(); err != nil {
		t.Fatal(err)
	}
}
