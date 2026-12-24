package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/app"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

func TestDevstackThroughRealOpenSSH(t *testing.T) {
	home := os.Getenv("GITSI_E2E_SSH_HUBHOME")
	control := os.Getenv("GITSI_E2E_GATEWAY_CONTROL")
	if home == "" || control == "" {
		t.Skip("requires the disposable OpenSSH server from scripts/e2e-ssh.ps1")
	}
	if err := procx.Background(exec.Command("docker", "--context", "default", "info", "--format", "{{.ServerVersion}}")).Run(); err != nil {
		t.Skip("requires Docker")
	}
	hubBinary := filepath.Join(home, ".gitsi", "gitsi.exe")
	if err := os.MkdirAll(filepath.Dir(hubBinary), 0o700); err != nil {
		t.Fatal(err)
	}
	buildGitsi(t, hubBinary)
	write := func(path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, ".gitsi", "config.json"), []byte("{\"version\":1,\"role\":\"hub\"}"))
	oldGateway(t, home, gateway.Options{Directory: filepath.Join(home, ".gitsi", "gateway"), Control: control})

	dir := t.TempDir()
	edgeHome := filepath.Join(dir, "edge")
	port, err := strconv.Atoi(os.Getenv("GITSI_E2E_SSH_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	edgeCfg, _ := json.Marshal(map[string]any{
		"version": 1, "role": "edge",
		"hub":    map[string]any{"host": "127.0.0.1", "user": os.Getenv("USERNAME"), "port": port, "key_file": os.Getenv("GITSI_E2E_SSH_KEY")},
		"policy": map[string]any{"allow_send": true, "allow_exec": true, "allow_gateway": true},
	})
	write(filepath.Join(edgeHome, ".gitsi", "config.json"), edgeCfg)
	t.Setenv("USERPROFILE", edgeHome)
	t.Setenv("HOME", edgeHome)
	t.Setenv("GITSI_GATEWAY_DIR", filepath.Join(edgeHome, ".gitsi", "gateway"))

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Close() })
	go serveGatewayEcho(target)
	t.Setenv("DEVSTACK_E2E_TARGET", target.Addr().String())
	endpoint := testhome.FreeAddress()
	_, listenerPort, _ := net.SplitHostPort(endpoint)
	project := fmt.Sprintf("devstack-ssh-%x", time.Now().UnixNano())
	secondEndpoint := testhome.FreeAddress()
	_, secondPort, _ := net.SplitHostPort(secondEndpoint)
	manifest := fmt.Sprintf(`x-devstack:
  version: 1
  project: %s
  mode: hub
  compose:
    fixture:
      files: [compose.yml]
  components:
    remote: {kind: virtual}
    second: {kind: virtual}
    values:
      group: fixture
      service: values
      required: [LAB_REQUIRED]
  environments:
    dev:
      private: private/fixture.json
      targets:
        remote:
          address_var: DEVSTACK_E2E_TARGET
          port: %s
          protocol: echo
          network: loopback
        second:
          address_var: DEVSTACK_E2E_TARGET
          port: %s
          protocol: echo
          network: loopback
`, project, listenerPort, secondPort)
	file := filepath.Join(dir, "fixture", "devstack.yml")
	write(file, []byte(manifest))
	write(filepath.Join(filepath.Dir(file), "compose.yml"), []byte(`services:
  values:
    image: busybox:1.37
    ports: ["${LAB_BIND:-127.0.0.1::8888}"]
    environment:
      LAB_REQUIRED: ${LAB_REQUIRED:-}
`))

	command := func(verb string, more ...string) []string {
		return append([]string{"--json", "devstack", verb, "--manifest", file, "--env", "dev"}, more...)
	}
	grace := gateway.IdleGrace
	gateway.IdleGrace = 2 * time.Second // the supervisor ends once its targets are idle
	t.Cleanup(func() { gateway.IdleGrace = grace })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	work := filepath.Join(home, ".gitsi", "devstack", project)
	private := filepath.Join(work, "private", "fixture.json")
	checkPlan := func(values, expected string) {
		t.Helper()
		write(private, []byte(values))
		var out, diagnostic bytes.Buffer
		code := app.Run(ctx, command("plan", "--service", "values"), strings.NewReader(""), &out, &diagnostic)
		if (code == 0) != (expected == "") || !strings.Contains(out.String(), "compose.yml") ||
			expected != "" && !strings.Contains(out.String(), expected) ||
			strings.Contains(out.String()+diagnostic.String(), "private-fixture-value") {
			t.Fatalf("plan returned %d: %s%s", code, out.String(), diagnostic.String())
		}
		entries, err := os.ReadDir(work)
		if err != nil || len(entries) != 1 || entries[0].Name() != "private" {
			t.Fatalf("plan changed its project workspace: %v, %v", entries, err)
		}
	}
	checkPlan(`{"LAB_BIND":"127.0.0.1::8888","LAB_REQUIRED":"private-fixture-value"}`, "")
	checkPlan(`{"LAB_BIND":"127.0.0.1::8888"}`, "required variable LAB_REQUIRED")
	checkPlan(`{"LAB_BIND":"private-fixture-value", "LAB_REQUIRED":"private-fixture-value"}`, "invalid effective Compose configuration")
	checkPlan(`null`, "must contain a JSON string map")
	write(private, []byte(`{}`))

	hub := func(input string, args ...string) string {
		t.Helper()
		cmd := procx.Background(exec.CommandContext(ctx, hubBinary, append([]string{"--json", "devstack"}, args...)...))
		cmd.Env = append(os.Environ(), "USERPROFILE="+home, "HOME="+home)
		cmd.Stdin = strings.NewReader(input)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hub %v: %v\n%s", args, err, raw)
		}
		return string(raw)
	}
	write(filepath.Join(filepath.Dir(file), "private", "fixture.json"), []byte(`{"LAB_REQUIRED":"never-transfer-this-file"}`))
	var registered struct {
		Digest string `json:"sha256"`
	}
	if err := json.Unmarshal([]byte(hub("", "register", "--manifest", file)), &registered); err != nil || len(registered.Digest) != 64 {
		t.Fatalf("registration returned %+v, %v", registered, err)
	}
	if out := hub("", "projects"); !strings.Contains(out, registered.Digest) {
		t.Fatalf("projects did not list the new registration: %s", out)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	command = func(verb string, more ...string) []string {
		return append([]string{"--json", "devstack", verb, "--project", project, "--env", "dev"}, more...)
	}
	if out := hub("", "config", "list", "--project", project, "--env", "dev", "--service", "values"); !strings.Contains(out, `"LAB_REQUIRED": false`) {
		t.Fatalf("missing hub value was not reported: %s", out)
	}
	template := filepath.Join(dir, "hub configuration.json")
	hub("", "config", "template", "--project", project, "--env", "dev", "--service", "values", "--out", template)
	if raw, err := os.ReadFile(template); err != nil || !bytes.Contains(raw, []byte(`"LAB_REQUIRED": null`)) {
		t.Fatalf("hub template should contain the missing variable name and a null value: %s, %v", raw, err)
	}
	write(template, []byte("\xef\xbb\xbf"+`{"LAB_REQUIRED":"configured-on-hub-ñ"}`))
	hub("", "config", "import", "--project", project, "--env", "dev", "--file", template)
	if raw, err := os.ReadFile(private); err != nil || !bytes.Contains(raw, []byte("configured-on-hub-ñ")) {
		t.Fatalf("UTF-8 import did not preserve the fixture value: %v", err)
	}
	t.Setenv("DEVSTACK_E2E_TARGET", "")
	edge := func(input string, args ...string) string {
		t.Helper()
		var out, diagnostic bytes.Buffer
		if code := app.Run(ctx, args, strings.NewReader(input), &out, &diagnostic); code != 0 {
			t.Fatalf("edge %v returned %d: %s%s", args, code, out.String(), diagnostic.String())
		}
		return out.String()
	}
	if out := edge("", command("config", "list", "--service", "remote")...); !strings.Contains(out, `"DEVSTACK_E2E_TARGET": false`) {
		t.Fatalf("missing edge value was not reported: %s", out)
	}
	if out := edge("", command("config", "template", "--service", "remote")...); !strings.Contains(out, `"DEVSTACK_E2E_TARGET": null`) {
		t.Fatalf("edge template should contain its missing destination: %s", out)
	}
	input, err := json.Marshal(map[string]string{"DEVSTACK_E2E_TARGET": target.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	edge(string(input), command("config", "import")...)
	if out := edge("", command("config", "template", "--service", "remote")...); strings.TrimSpace(out) != "{}" {
		t.Fatalf("edge template repeated a configured destination: %s", out)
	}
	out := edge("", command("plan", "--service", "values", "--service", "remote")...)
	if !strings.Contains(out, "compose.yml") || strings.Contains(out, "configured-on-hub") || strings.Contains(out, target.Addr().String()) {
		t.Fatalf("registered plan exposed private values or omitted public files: %s", out)
	}
	if _, err := os.Stat(filepath.Join(work, "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registered plan changed applied state: %v", err)
	}
	cache := filepath.Join(edgeHome, ".gitsi", "devstack", project, "registry", "snapshots", registered.Digest)
	if _, err := os.Stat(filepath.Join(cache, "devstack.yml")); err != nil {
		t.Fatalf("registered project was not cached on the edge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "private", "fixture.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private file was transferred: %v", err)
	}

	start := func(edgeCtx context.Context) <-chan int {
		t.Helper()
		done := make(chan int, 1)
		var out, diagnostic lockedBuf
		go func() {
			done <- app.Run(edgeCtx, command("up", "--service", "remote", "--service", "second"), strings.NewReader(""), &out, &diagnostic)
		}()
		deadline := time.Now().Add(60 * time.Second)
		for !strings.Contains(out.String(), "\"applied\"") && time.Now().Before(deadline) {
			select {
			case code := <-done:
				t.Fatalf("up terminated (%d): %s%s", code, out.String(), diagnostic.String())
			case <-time.After(250 * time.Millisecond):
			}
		}
		if !strings.Contains(out.String(), "\"applied\"") {
			t.Fatalf("up did not apply: %s%s", out.String(), diagnostic.String())
		}
		if !json.Valid([]byte(out.String())) || !strings.Contains(diagnostic.String(), "Starting the devstack on the hub") && !strings.Contains(diagnostic.String(), "The applied selection is unchanged") {
			t.Fatalf("expected JSON on stdout and hub progress on stderr: %s%s", out.String(), diagnostic.String())
		}
		return done
	}
	stopped := func(done <-chan int) {
		t.Helper()
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("supervisor stopped with code %d", code)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("edge process did not stop supervising")
		}
	}
	edgeCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	done := start(edgeCtx)
	assertEcho := func(endpoint string) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", endpoint, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		message := []byte("Echo over a paired SSH gateway")
		if _, err := conn.Write(message); err != nil {
			t.Fatal(err)
		}
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(conn)
		if err != nil || !bytes.Equal(message, got) {
			t.Fatalf("loopback listener did not reach edge: %v", err)
		}
	}
	assertEcho(endpoint)
	assertEcho(secondEndpoint)
	status := func(expected string) {
		t.Helper()
		last := ""
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
			var out, diagnostic bytes.Buffer
			if code := app.Run(ctx, command("status"), strings.NewReader(""), &out, &diagnostic); code == 0 && strings.Contains(out.String(), expected) {
				return
			}
			last = out.String() + diagnostic.String()
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("status did not report %q; last answer: %s", expected, last)
	}
	// which edge serves the destination and since when, and once it stops, until when it did (#56)
	status("served by ")
	disconnect()
	stopped(done)
	status(" served it until ")
	done = start(ctx)
	status("served by ")
	stop := func(more ...string) {
		t.Helper()
		var out, diagnostic bytes.Buffer
		if code := app.Run(ctx, command("stop", more...), strings.NewReader(""), &out, &diagnostic); code != 0 {
			t.Fatalf("stop (%d): %s", code, diagnostic.String())
		}
	}
	rawKey, err := os.ReadFile(os.Getenv("GITSI_E2E_SSH_KEY") + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(project + "/" + strings.Fields(string(rawKey))[1]))
	edgeID := fmt.Sprintf("ds-%x", hash[:8])
	gatewayHub := gateway.Options{Directory: filepath.Join(home, ".gitsi", "gateway"), Control: control}
	firstName := gateway.DevstackListenerName(project, "remote")
	secondName := gateway.DevstackListenerName(project, "second")
	var edgeStatus struct {
		Targets map[string]struct{ Revisions []uint64 }
	}
	raw := gatewayCall(t, gatewayHub, gateway.Command{Verb: "edge", Action: "show", Name: edgeID})
	if err := json.Unmarshal([]byte(raw), &edgeStatus); err != nil {
		t.Fatal(err)
	}
	revisions := edgeStatus.Targets[firstName].Revisions
	if len(revisions) == 0 {
		t.Fatal("missing first target revision")
	}
	compatibility := testhome.FreeAddress()
	_, portText, _ := net.SplitHostPort(compatibility)
	compatibilityPort, _ := strconv.Atoi(portText)
	gatewayCall(t, gatewayHub, gateway.Command{Verb: "listener", Action: "add", Name: "compatibility", Port: compatibilityPort, Consumer: firstName, EdgeOnly: true})
	gatewayCall(t, gatewayHub, gateway.Command{Verb: "profile", Action: "set", Name: "compatibility", Profile: "edge",
		Edge: edgeID, Target: firstName, Revision: revisions[len(revisions)-1]})
	gatewayCall(t, gatewayHub, gateway.Command{Verb: "config", Action: "apply"})
	stop("--service", "remote")
	if conn, err := net.DialTimeout("tcp", endpoint, time.Second); err == nil {
		conn.Close()
		t.Fatal("retired listener still accepts new connections")
	}
	assertEcho(secondEndpoint)
	assertEcho(compatibility)
	gatewayCall(t, gatewayHub, gateway.Command{Verb: "listener", Action: "remove", Name: "compatibility"})
	gatewayCall(t, gatewayHub, gateway.Command{Verb: "config", Action: "apply"})
	catalogUpdated := false
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		raw := gatewayCall(t, gatewayHub, gateway.Command{Verb: "edge", Action: "show", Name: edgeID})
		if !strings.Contains(raw, firstName) && strings.Contains(raw, secondName) {
			catalogUpdated = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !catalogUpdated {
		t.Fatal("edge did not withdraw the retired target from its outbound catalog")
	}
	stop()
	stopped(done)
	if raw, err := os.ReadFile(filepath.Join(work, "state.json")); err != nil || bytes.Contains(raw, []byte("\"applied\"")) {
		t.Fatalf("invalid hub state after stop: %v", err)
	}
	if conn, err := net.DialTimeout("tcp", secondEndpoint, time.Second); err == nil {
		conn.Close()
		t.Fatal("second listener remained after full stop")
	}
	entries, err := os.ReadDir(filepath.Join(home, ".gitsi", "mailbox", "inbox"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if raw, err := os.ReadFile(filepath.Join(home, ".gitsi", "mailbox", "inbox", entry.Name(), "meta.json")); err == nil && bytes.Contains(raw, []byte("devstack-plan-")) {
			t.Fatal("transient plan upload remained in the mailbox")
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw := gatewayCall(t, gatewayHub, gateway.Command{Verb: "edge", Action: "list"})
		var peers map[string]bool
		if err := json.Unmarshal([]byte(raw), &peers); err != nil {
			t.Fatal(err)
		}
		if len(peers) == 1 {
			for _, connected := range peers {
				if !connected {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("gateway still had a connected edge after stop")
}

// oldGateway leaves on the hub a gateway of a gitsi from before an update: up must replace it with one of its own version, which
// goes on after the ssh session that started it. The rest of the test runs over that one.
func oldGateway(t *testing.T, home string, opts gateway.Options) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "old.exe")
	buildGitsiVersion(t, exe, "0.0.1")
	running := func() string {
		raw, err := gateway.Call(context.Background(), opts, gateway.Command{Verb: "status"})
		var s struct{ Version string }
		if err != nil || json.Unmarshal(raw, &s) != nil {
			return ""
		}
		return s.Version
	}
	cmd := procx.Background(exec.Command(exe, "gateway", "up"))
	cmd.Env = append(os.Environ(), "USERPROFILE="+home, "HOME="+home, "GITSI_GATEWAY_DIR="+opts.Directory, "GITSI_GATEWAY_CONTROL="+opts.Control)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	t.Cleanup(func() {
		if got := running(); got != version.Version {
			t.Errorf("the hub's gateway runs %q, want %s", got, version.Version)
		}
		_, _ = gateway.Call(context.Background(), opts, gateway.Command{Verb: "down"})
		for until := time.Now().Add(7 * time.Second); running() != "" && time.Now().Before(until); {
			time.Sleep(50 * time.Millisecond)
		}
		select {
		case <-ended:
		default:
			t.Error("the old gateway was not stopped")
			_ = cmd.Process.Kill()
			<-ended
		}
	})
	for until := time.Now().Add(10 * time.Second); running() != "0.0.1"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the old gateway did not start")
		}
	}
}
