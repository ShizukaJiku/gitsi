package devstack

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

const dockerTestJDK = "eclipse-temurin:21-jdk"

func TestDockerDebugJVM(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	e := fixture(t)
	e.Run = Exec
	project := fmt.Sprintf("gitsi-jvm-lab-%x", time.Now().UnixNano())
	image := project + ":local"
	repo := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(ctx, dir, nil, nil, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(e.Source, "Dockerfile", "FROM "+dockerTestJDK+"\n"+`
WORKDIR /fixture
COPY Orders.java .
RUN javac -g Orders.java
CMD ["sh", "-c", "exec java $JAVA_OPTS Orders"]
`)
	write(e.Source, "compose.yml", "services:\n  api:\n    image: "+image+"\n    ports: ['127.0.0.1::8080']\n")
	write(repo, "Orders.java", strings.ReplaceAll(jvmFixture, "@BODY@", "shared baseline"))
	run(repo, "git", "init", "-q", "-b", "development")
	run(repo, "git", "add", "Orders.java")
	run(repo, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "baseline")
	e.Manifest.Project, e.Manifest.Mode = project, "hub"
	e.Bridge = t.TempDir()
	e.Manifest.Compose = map[string]Group{"sample": {Name: project, Files: []string{"compose.yml"}}}
	e.Manifest.Repositories = map[string]Repository{"app": {Origin: "https://unreachable.invalid/app.git", Branch: "development"}}
	service := Component{Group: "sample", Service: "api", Repo: "app", Image: image, Debug: "jvm", Build: &Build{Docker: &DockerImage{Dockerfile: "Dockerfile"}}}
	e.Manifest.Components = map[string]Component{"api": service}
	bridge := filepath.Join(e.Bridge, "app.git")
	run(e.Bridge, "git", "init", "--quiet", "--bare", bridge)
	run(repo, "git", "push", "--quiet", bridge, "HEAD:refs/gitsi/mirror/development")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = e.Stop(cleanup, nil)
		if _, err := e.compose(cleanup, service, "down", "--volumes"); err != nil {
			t.Error(err)
		}
		_, _ = Exec(cleanup, e.Source, nil, nil, "docker", "image", "rm", image)
	})
	if _, err := e.Apply(ctx, []string{"api"}, false); err != nil {
		log, _ := os.ReadFile(filepath.Join(e.Work, "build-logs", "api.log"))
		t.Fatalf("apply: %v\n%s", err, log)
	}
	endpoint := func(want string) string {
		t.Helper()
		out, err := e.compose(ctx, service, "port", "api", "8080")
		if err != nil {
			t.Fatal(err)
		}
		url := "http://" + strings.TrimSpace(string(out)) + "/orders"
		client := http.Client{Timeout: time.Second}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			res, err := client.Get(url)
			if err == nil {
				raw, readErr := io.ReadAll(res.Body)
				res.Body.Close()
				if readErr != nil || res.StatusCode != 200 || string(raw) != want {
					t.Fatalf("query returned %d %q (%v), want %q", res.StatusCode, raw, readErr, want)
				}
				return url
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("could not query %s", url)
		return ""
	}
	endpoint("shared baseline")
	editable, err := e.CheckoutEditable(ctx, "app", filepath.Join(t.TempDir(), "developer-worktree"))
	if err != nil {
		t.Fatal(err)
	}
	if editable.Commit != run(repo, "git", "rev-parse", "HEAD") || editable.Branch != "development" {
		t.Fatalf("unexpected checkout: %+v", editable)
	}
	write(editable.Path, "Orders.java", strings.ReplaceAll(jvmFixture, "@BODY@", "uncommitted edit"))
	if _, err := e.CheckoutEditable(ctx, "app", editable.Path); err == nil {
		t.Fatal("checkout allowed replacing a developer's edits")
	}
	state, err := e.Develop(ctx, Development{Action: "debug", Service: "api", Repository: "app", Worktree: editable.Path})
	if err != nil {
		t.Fatal(err)
	}
	debugger := t.TempDir()
	write(debugger, "Debugger.java", debuggerFixture)
	endpoint("uncommitted edit")
	port := state.Applied.Services["api"].DebugPort
	if port == 0 {
		t.Fatal("missing JVM debugger port")
	}
	id, err := e.compose(ctx, service, "ps", "-q", "api")
	if err != nil {
		t.Fatal(err)
	}
	cmd := procx.Background(exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "container:"+strings.TrimSpace(string(id)),
		"--mount", "type=bind,source="+debugger+",target=/debug,readonly",
		dockerTestJDK, "java", "--add-modules", "jdk.jdi", "/debug/Debugger.java", "5005", "http://127.0.0.1:8080/orders"))
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "breakpoint reached on the query thread" {
		t.Fatalf("JVM debugger: %v\n%s%s", err, out, diagnostics.String())
	}
	if _, err := e.Develop(ctx, Development{Action: "undo", Service: "api", Repository: "app"}); err != nil {
		t.Fatal(err)
	}
	endpoint("shared baseline")

	// deploy: the same source without the debugger, and it says where it came from
	from := &EdgeSource{Edge: "dev@laptop", Branch: "feat/local", Commit: editable.Commit}
	state, err = e.Develop(ctx, Development{Action: "deploy", Service: "api", Repository: "app", Worktree: editable.Path, From: from})
	if err != nil {
		t.Fatal(err)
	}
	endpoint("uncommitted edit")
	if v := state.Applied.Services["api"]; v.DebugPort != 0 || !v.Hold || v.From == nil || *v.From != *from {
		t.Fatalf("deployed version: %+v", v)
	}
	if out, err := e.compose(ctx, service, "port", "api", "5005"); err == nil && strings.TrimSpace(string(out)) != "" && !strings.HasSuffix(strings.TrimSpace(string(out)), ":0") {
		t.Fatalf("deploy published the debugger: %s", out)
	}
}

const jvmFixture = `
import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;

class Orders {
    public static void main(String[] args) throws Exception {
        var server = HttpServer.create(new InetSocketAddress(8080), 0);
        server.createContext("/orders", exchange -> {
            try (exchange) {
                var body = version().getBytes(StandardCharsets.UTF_8);
                exchange.sendResponseHeaders(200, body.length);
                exchange.getResponseBody().write(body);
            }
        });
        server.start();
    }

    static String version() {
        return "@BODY@";
    }
}
`

const debuggerFixture = `
import com.sun.jdi.Bootstrap;
import com.sun.jdi.event.BreakpointEvent;
import com.sun.jdi.request.EventRequest;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.util.concurrent.TimeUnit;

class Debugger {
    public static void main(String[] args) throws Exception {
        var connector = Bootstrap.virtualMachineManager().attachingConnectors().stream()
            .filter(c -> c.name().equals("com.sun.jdi.SocketAttach")).findFirst().orElseThrow();
        var config = connector.defaultArguments();
        config.get("hostname").setValue("127.0.0.1");
        config.get("port").setValue(args[0]);
        config.get("timeout").setValue("5000");
        var vm = connector.attach(config);
        try {
            var method = vm.classesByName("Orders").get(0).methodsByName("version").get(0);
            var request = vm.eventRequestManager().createBreakpointRequest(method.location());
            request.setSuspendPolicy(EventRequest.SUSPEND_EVENT_THREAD);
            request.enable();
            var query = HttpRequest.newBuilder(URI.create(args[1])).build();
            var result = HttpClient.newHttpClient().sendAsync(query, HttpResponse.BodyHandlers.ofString());
            long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(10);
            boolean hit = false;
            while (!hit && System.nanoTime() < deadline) {
                var events = vm.eventQueue().remove(1000);
                if (events != null) {
                    hit = events.stream().anyMatch(event -> event instanceof BreakpointEvent b && b.location().equals(method.location()));
                    events.resume();
                }
            }
            var response = result.get(5, TimeUnit.SECONDS);
            if (!hit || response.statusCode() != 200 || !response.body().equals("uncommitted edit")) {
                throw new AssertionError("the query did not hit the edited code");
            }
            System.out.println("breakpoint reached on the query thread");
        } finally {
            vm.dispose();
        }
    }
}
`
