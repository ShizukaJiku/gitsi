package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Maven receives the proxy as settings (it ignores the variables) and the image build as arguments naming the host as a
// container reaches it.
func TestBuildsReceiveTheProxy(t *testing.T) {
	work, repo := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "target", "app-1.0.jar"), []byte("jar"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := mavenGlobalSettings
	t.Cleanup(func() { mavenGlobalSettings = old })
	mavenGlobalSettings = func() string { return "" }
	var settings, image string
	e := Engine{Work: work, Source: work, Proxy: "http://gitsi:SECRET@127.0.0.1:4000"}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if i := slices.Index(args, "-gs"); i >= 0 {
			raw, err := os.ReadFile(args[i+1])
			settings = string(raw)
			return nil, err
		}
		image = strings.Join(args, " ")
		return nil, nil
	}
	env := map[string]string{"GITSI_DEVSTACK_COMPONENT": "app", "GITSI_DEVSTACK_REPO": repo}
	e.proxyEnv(env)
	if err := e.runBuild(context.Background(), &Build{Maven: &MavenImage{Java: "21", Dockerfile: "Dockerfile"}}, env); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<protocol>https</protocol><host>127.0.0.1</host><port>4000</port>", "<password>SECRET</password>"} {
		if !strings.Contains(settings, want) {
			t.Fatalf("settings lack %s: %s", want, settings)
		}
	}
	if !strings.Contains(image, "--build-arg HTTPS_PROXY=http://gitsi:SECRET@host.docker.internal:4000") {
		t.Fatalf("image build: %s", image)
	}
	if left, _ := filepath.Glob(filepath.Join(work, "maven-proxy-*")); len(left) != 0 {
		t.Fatalf("settings with the password were left behind: %v", left)
	}
	if got := failureCause([]byte("proxy http://gitsi:SECRET@host.docker.internal:4000 refused"), env); strings.Contains(got, "SECRET") {
		t.Fatalf("the password must not be shown: %s", got)
	}
	if got := (Engine{}).proxyBuildArgs(); got != nil {
		t.Fatalf("without a proxy nothing changes: %v", got)
	}
}

// The installation's own settings (mirrors) survive: the proxy goes inside the real <proxies>, never into the commented
// example of the stock file, and a file that is missing or broken gives just the proxy.
func TestAddMavenProxiesKeepsTheInstallationSettings(t *testing.T) {
	const p = "<proxy>P</proxy>"
	stock := "<settings><!-- <proxies><proxy>example</proxy></proxies> --><mirrors><mirror>M</mirror></mirrors></settings>\n"
	got := addMavenProxies(stock, p)
	if !strings.Contains(got, "<mirror>M</mirror>") || !strings.Contains(got, "</mirrors><proxies>"+p+"</proxies></settings>") ||
		!strings.Contains(got, "<!-- <proxies><proxy>example</proxy></proxies> -->") {
		t.Fatalf("stock file: %s", got)
	}
	got = addMavenProxies("<settings><proxies><proxy>own</proxy></proxies></settings>", p)
	if got != "<settings><proxies>"+p+"<proxy>own</proxy></proxies></settings>" {
		t.Fatalf("existing proxies: %s", got)
	}
	for _, bad := range []string{"", "<settings><mirrors>"} {
		if got := addMavenProxies(bad, p); got != "<settings><proxies>"+p+"</proxies></settings>\n" {
			t.Fatalf("%q: %s", bad, got)
		}
	}
}

// A private value that holds another one must not show the rest of it, whatever the order they come in.
func TestRedactHidesAValueThatHoldsAnother(t *testing.T) {
	env := map[string]string{"USER_NAME": "orders", "PASSWORD": "orders-7Qx!", "URL": "db://orders:orders-7Qx!@db"}
	for range 50 {
		if got := redactLog([]byte("login orders-7Qx! to db://orders:orders-7Qx!@db failed"), env); got != "login *** to *** failed" {
			t.Fatal(got)
		}
	}
}
