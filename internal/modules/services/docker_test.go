package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestParseDockerPortsTakesPublishedTCPOnce(t *testing.T) {
	out := "db|0.0.0.0:5432->5432/tcp, [::]:5432->5432/tcp\r\n" +
		"web|127.0.0.1:8080->80/tcp, 0.0.0.0:8443->443/tcp\r\n" +
		"cache|6379/tcp\r\n" + // not published
		"dns|0.0.0.0:53->53/udp\r\n" +
		"range|0.0.0.0:9000-9001->9000-9001/tcp\r\n" +
		"bad name|0.0.0.0:7000->7000/tcp\r\n" +
		"\r\n"
	got := parseDockerPorts(out)
	var s []string
	for _, x := range got {
		s = append(s, fmt.Sprintf("%s:%d->%d", x.Name, x.LocalPort, x.RemotePort))
	}
	if strings.Join(s, " ") != "db:5432->5432 web:8080->8080 web-8443:8443->8443 range:9000->9000 range-9001:9001->9001" {
		t.Fatalf("%v", s)
	}
}

// dockerTr is a hub that serves this module's operations in process, with ps as its `docker ps` output (code != 0: docker
// failed), and records the operations asked for and the requested tunnels.
type dockerTr struct {
	fakeTr
	ps   string
	code int
	ops  []string
	raw  string // when set, the hub's whole answer, as it came
}

func (d *dockerTr) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if d.raw != "" {
		_, err := io.WriteString(stdout, d.raw)
		return 0, err
	}
	ops := module.IndexHubOps(dockerOps(func(context.Context) (string, error) {
		if d.code != 0 {
			return "", fmt.Errorf("exit status %d: docker: command not found", d.code)
		}
		return d.ps, nil
	}))
	hub := &module.Env{Config: &config.Config{Role: config.RoleHub}, Stdout: stdout, Stderr: stderr}
	return 0, hubop.Serve(ctx, stdin, stdout, stderr, func(name string) (hubop.Handler, error) {
		d.ops = append(d.ops, name)
		op, ok := ops[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: name}
		}
		return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, hub, a, emit)
		}, nil
	})
}

func (d *dockerTr) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("2.0: the edge sends the hub no script for svc")
}

func TestUpDockerOpensATunnelPerPublishedPortAndSkipsBusyOnes(t *testing.T) {
	free := testhome.FreePort()
	busy, _ := net.Listen("tcp", "127.0.0.1:0")
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	tr := &dockerTr{ps: fmt.Sprintf("db|0.0.0.0:%d->5432/tcp\nweb|0.0.0.0:%d->80/tcp\n", free, busyPort)}
	e, out := env(t, tr)
	e.Config.Policy.AllowServices = true

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- upCmd(ctx, e, []string{"-docker"}) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Join(tr.ops, ",") != "services.docker-ps" || len(tr.got) != 1 || tr.got[0].LocalPort != free || tr.got[0].RemotePort != free {
		t.Fatalf("one tunnel per published port (same port on both sides): %+v", tr.got)
	}
	if !strings.Contains(out.String(), fmt.Sprintf("web skipped: local port %d cannot be used", busyPort)) {
		t.Fatalf("the busy one is warned about and skipped:\n%s", out)
	}
	if len(e.Config.Services) != 0 {
		t.Fatal("-docker does not touch the catalog")
	}
}

func TestUpDockerErrors(t *testing.T) {
	e, _ := env(t, &dockerTr{code: 1})
	e.Config.Policy.AllowServices = true
	if err := upCmd(context.Background(), e, []string{"-docker"}); err == nil || !strings.Contains(err.Error(), "Docker running") {
		t.Fatalf("without docker on the hub: %v", err)
	}
	e, _ = env(t, &dockerTr{ps: "cache|6379/tcp\n"})
	e.Config.Policy.AllowServices = true
	if err := upCmd(context.Background(), e, []string{"-docker"}); err == nil || !strings.Contains(err.Error(), "no hub container") {
		t.Fatalf("nothing published: %v", err)
	}
	if err := upCmd(context.Background(), e, []string{"-docker", "postgres"}); err == nil || !strings.Contains(err.Error(), "does not combine") {
		t.Fatalf("%v", err)
	}
}

// On a hub without docker on its PATH the operation fails with the same advice the edge gave before 2.0, and the policy it needs
// is the one 'svc up' declares.
func TestDockerPsOnAHubWithoutDocker(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	op := mod{}.HubOps()[0]
	if op.Name != "services.docker-ps" || op.Feature != policy.Services {
		t.Fatalf("%+v", op)
	}
	if _, err := op.Run(context.Background(), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "is Docker running on the hub?") {
		t.Fatalf("%v", err)
	}
}

// What the hub answers becomes tunnels only after the edge checks it: a bad name or port is dropped. Without the services
// policy the edge does not ask.
func TestDockerServicesChecksTheHubAnswer(t *testing.T) {
	tr := &dockerTr{raw: `{"v":1,"ok":true,"result":[{"name":"db","remote_port":5432,"local_port":1},{"name":"a;b","remote_port":80},{"name":"x","remote_port":70000}]}`}
	e, _ := env(t, tr)
	e.Config.Policy.AllowServices = true
	got, err := dockerServices(context.Background(), e)
	if err != nil || len(got) != 1 || got[0] != (config.Service{Name: "db", RemotePort: 5432, LocalPort: 5432}) {
		t.Fatalf("%+v %v", got, err)
	}

	tr = &dockerTr{ps: "db|0.0.0.0:5432->5432/tcp\n"}
	e, _ = env(t, tr)
	if _, err := dockerServices(context.Background(), e); err == nil || len(tr.ops) != 0 {
		t.Fatalf("without services the edge does not ask the hub: %v %v", err, tr.ops)
	}
}

// docker joins consecutive ports into one range: each is a tunnel, unless they are too many to be services.
func TestDockerRangesAreOnePortEach(t *testing.T) {
	got := parseDockerPorts("minio|0.0.0.0:9000-9001->9000-9001/tcp, [::]:9000-9001->9000-9001/tcp\nftp|0.0.0.0:30000-30099->30000-30099/tcp\nodd|0.0.0.0:7-x->7/tcp\n")
	if len(got) != 2 || got[0].Name != "minio" || got[0].RemotePort != 9000 || got[1].Name != "minio-9001" || got[1].RemotePort != 9001 {
		t.Fatalf("%+v", got)
	}
}
