package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Most tests here describe a Windows hub with fakes: they run the same wherever the tests run.
func init() { hostOS = "windows" }

// unixHub answers as a healthy Linux hub's shell: the POSIX probe works, a PowerShell string does not.
type unixHub struct {
	fakeTr
	cmds *[]string
}

func (u unixHub) Run(_ context.Context, c string) (transport.Result, error) {
	*u.cmds = append(*u.cmds, c)
	switch {
	case c == "echo gitsi-ok":
		return transport.Result{Stdout: "gitsi-ok\n"}, nil
	case strings.HasPrefix(c, `echo "sh=`):
		return transport.Result{Stdout: "sh=Linux git=True repos=True\n"}, nil
	}
	return transport.Result{Stderr: "syntax error", ExitCode: 2}, nil
}

func TestEdgeChecksOfAUnixHub(t *testing.T) {
	c := cfg()
	c.Hub.OS = "linux"
	var cmds []string
	rs := EdgeChecks(context.Background(), c, unixHub{cmds: &cmds}, deps(nil, netstatSample), Options{Layout: annLayout})
	l := levels(rs)
	if l["hub shell"] != Pass || l["git on the hub"] != Pass || l["repos folder"] != Pass {
		t.Fatalf("%+v %q", rs, cmds)
	}
}

// On an edge with Linux or macOS the diagnosis neither asks for Windows' OpenSSH nor vouches for ports it cannot read.
func TestEdgeChecksOnUnix(t *testing.T) {
	old := hostOS
	hostOS = "linux"
	defer func() { hostOS = old }()
	d := deps(nil, netstatSample)
	d.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	l := levels(EdgeChecks(t.Context(), cfg(), fakeTr{}, d, Options{Layout: annLayout}))
	if _, vouched := l["edge client only"]; vouched || l["tool ssh"] != Pass || l["tool scp"] != Pass || l["listening ports"] != Info {
		t.Fatalf("%v", l)
	}
}

func TestHubChecksOnUnixRunNoPowerShell(t *testing.T) {
	old := hostOS
	hostOS = "linux"
	defer func() { hostOS = old }()
	d := deps(nil, "")
	d.Output = func(_ context.Context, name string, _ ...string) (string, error) {
		if name == "powershell" || name == "netstat" {
			t.Errorf("a Unix hub does not run %s", name)
		}
		return "", nil
	}
	rs := HubChecks(context.Background(), cfg(), d)
	for _, r := range rs {
		if r.Level == Fail {
			t.Errorf("%+v", r)
		}
	}
	if levels(rs)["sshd and firewall"] != Info {
		t.Fatalf("it says what it did not check: %+v", rs)
	}
}
