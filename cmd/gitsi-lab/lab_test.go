package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScenarioContract(t *testing.T) {
	ids := strings.Fields(catalog)
	if len(ids) == 0 {
		t.Fatal("empty scenario catalog")
	}
	slices.Sort(ids)
	for _, platform := range systems {
		s := suite{hub: peer{OS: platform}}
		var names []string
		for _, tc := range s.cases() {
			if tc.run == nil || slices.Contains(names, tc.name) {
				t.Fatalf("missing or duplicate: %s", tc.name)
			}
			names = append(names, tc.name)
		}
		slices.Sort(names)
		if !slices.Equal(names, ids) {
			t.Fatalf("%s: %v", platform, names)
		}
	}
}

func TestCoverageGate(t *testing.T) {
	var r result
	r.summarize()
	if r.ok() {
		t.Fatal("empty result accepted")
	}
	for _, id := range strings.Fields(catalog) {
		r.Checks = append(r.Checks, check{Name: id})
		r.summarize()
		if r.ok() != (100*len(r.Checks) >= 95*r.Planned) {
			t.Fatalf("%d: %.3f", len(r.Checks), r.Coverage)
		}
	}
	if r.Coverage != 100 || len(r.Missing) != 0 {
		t.Fatal(r)
	}
	r.Checks[0].Failure = "regression"
	r.summarize()
	if r.ok() {
		t.Fatal("a failure cannot be hidden by full coverage")
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := writeReport(path, []result{r}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []result
	if err = json.Unmarshal(b, &parsed); err != nil || len(parsed) != 1 || parsed[0].Passed != 41 || parsed[0].ok() {
		t.Fatal(parsed, err)
	}
	r.Checks[0] = r.Checks[1]
	r.summarize()
	if r.ok() || len(r.Missing) != 1 {
		t.Fatal("duplicate check counted")
	}
	r.Checks[0] = check{Name: "invented"}
	r.summarize()
	if r.ok() {
		t.Fatal("unexpected scenario counted")
	}
}

func TestPeerValidation(t *testing.T) {
	key := "ssh-ed25519 " + strings.Repeat("A", 68)
	p := peer{"linux", "100.90.80.70", "runner", key, key}
	if !p.valid("linux") || p.valid("darwin") {
		t.Fatal(p)
	}
	for _, ip := range []string{"0.0.0.0", "127.0.0.1", "192.168.0.1", "100.128.0.1", "::1", "host"} {
		q := p
		q.IP = ip
		if q.valid(p.OS) {
			t.Fatal(ip)
		}
	}
	for _, bad := range []string{"", "a\nb", "../root", "-o", "runner root"} {
		q := p
		q.User = bad
		if q.valid(p.OS) {
			t.Fatal(bad)
		}
	}
	p.Client += "\n" + key
	if p.valid("linux") {
		t.Fatal("accepted additional key")
	}
	if portFor("other") != 0 || portFor("linux") == portFor("darwin") {
		t.Fatal("bad port mapping")
	}
}

func TestRefuseIncompleteMatrix(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITHUB_ACTIONS", "")
	args := []string{"-mode", "matrix", "-state", root}
	for _, a := range [][]string{args, {"-mode", "prepare"}, {"unexpected"}, {"-mode", "invalid"}, {"-bad"}} {
		if run(a) == nil {
			t.Fatal(a)
		}
	}
	if err := run([]string{"-help"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if run(args) == nil {
		t.Fatal("missing descriptors")
	}
	write := func(dir, data string) {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(root, "!")
	if run(args) == nil {
		t.Fatal("malformed identity")
	}
	write(root, "{}")
	if run(args) == nil {
		t.Fatal("missing peer")
	}
	write(filepath.Join(root, systems[0]), "!")
	if run(args) == nil {
		t.Fatal("malformed peer")
	}
	write(filepath.Join(root, systems[0]), "{}")
	if run(args) == nil {
		t.Fatal("empty peer")
	}
}

func TestCanceledAndFailedChecks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := suite{ctx: ctx, hub: peer{OS: runtime.GOOS}}
	if r := s.test(); r.ok() || r.Coverage != 0 {
		t.Fatal(r)
	}
	if err := ready(ctx, "127.0.0.1:0"); err == nil {
		t.Fatal("ready after cancel")
	}
	if _, err := s.command(0, "status"); err == nil {
		t.Fatal("canceled command")
	}
	cause := errors.New("test failure")
	if !errors.Is(contains("ok", cause, "ok"), cause) || contains("", nil, "lost") == nil || contains("abc", nil, "a", "b") != nil {
		t.Fatal("output matching")
	}
	s.ctx = context.Background()
	s.binary = filepath.Join(t.TempDir(), "missing")
	if r := s.test(); r.ok() || len(r.Checks) != 2 || r.Passed != 0 {
		t.Fatal("continue after failed pairing")
	}
	if _, err := s.start("unused"); err == nil {
		t.Fatal("missing program")
	}
	s.hub.OS = "windows"
	if s.shell("a", "b") != "b" {
		t.Fatal("wrong shell")
	}
	s.hub.OS = "darwin"
	if s.shell("a", "b") != "a" {
		t.Fatal("wrong shell")
	}
}

func TestReadinessAndFixtures(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if copyFile(src, dst) == nil || sameFile(src, nil) == nil {
		t.Fatal("missing source")
	}
	b := []byte("listening")
	if err := os.WriteFile(src, b, 0600); err != nil {
		t.Fatal(err)
	}
	if copyFile(src, dst) != nil || sameFile(dst, b) != nil || sameFile(dst, nil) == nil || copyFile(src, dst) == nil {
		t.Fatal("copy or compare")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if waitOutput(ctx, src, "listening") != nil || waitOutput(ctx, dir, "missing") == nil {
		t.Fatal("log")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err = ready(ctx, l.Addr().String()); err != nil {
		t.Fatal(err)
	}
	cancel()
	if waitOutput(ctx, dst, "missing") == nil {
		t.Fatal("missing event")
	}
}

// TestMain lets an instrumented lab test binary act as the private SSH adapter.
func TestMain(m *testing.M) {
	if self, _ := os.Executable(); strings.EqualFold(filepath.Base(self), exe("ssh")) && os.Getenv("GITSI_LAB_SSH") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestOpenSSH(t *testing.T) {
	bin := os.Getenv("GITSI_LAB_BINARY")
	if bin == "" {
		t.Skip("integration requires GITSI_LAB_BINARY")
	}
	report := os.Getenv("GITSI_LAB_REPORT")
	if report == "" {
		report = filepath.Join(t.TempDir(), "report.json")
	}
	if err := run([]string{"-gitsi", bin, "-sshd", os.Getenv("GITSI_LAB_SSHD"), "-report", report}); err != nil {
		t.Fatal(err)
	}
}

// A reachable TCP port is not a passing pair. Preserve the missing cases even
// when the peer never pairs and the completion handshake fails.
func TestMatrixFailures(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	local := peer{OS: "linux"}
	other := peer{OS: "windows", IP: "127.0.0.1"}
	root := t.TempDir()
	report := filepath.Join(root, "report.json")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := os.Mkdir(filepath.Join(root, "hub-windows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hub-windows", "done"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "missing")
	if err := runEdges(ctx, root, bin, report, local, port, []peer{local, other}); err == nil || !strings.Contains(err.Error(), "linux -> windows failed") {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	var records []result
	if err != nil || json.Unmarshal(data, &records) != nil || len(records) != 2 || records[1].ok() {
		t.Fatal(records, err)
	}
	if runEdges(ctx, root, bin, report, local, port, []peer{local}) == nil {
		t.Fatal("reused workspace")
	}
	if runEdges(ctx, t.TempDir(), bin, root, local, port, []peer{local}) == nil {
		t.Fatal("unwritable report")
	}
	cancel()
	if err = runEdges(ctx, root, bin, report, local, 0, []peer{{OS: "darwin", IP: "127.0.0.1"}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	data, err = os.ReadFile(report)
	if err != nil || json.Unmarshal(data, &records) != nil || len(records) != 1 || records[0].Coverage != 0 {
		t.Fatal(records, err)
	}
	if runEdges(ctx, root, bin, root, local, 0, []peer{local}) == nil {
		t.Fatal("missing report")
	}
}
