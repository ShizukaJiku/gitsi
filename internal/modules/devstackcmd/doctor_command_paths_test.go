package devstackcmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type doctorWriteError struct{}

func (doctorWriteError) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func TestDoctorCommandReportsTextJSONAndOutputErrors(t *testing.T) {
	engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}
	var stdout bytes.Buffer
	env := &module.Env{Stdout: &stdout, Stderr: io.Discard}
	if err := doctor(env, engine, nil, "shop", false); err != nil || !strings.Contains(stdout.String(), "nothing found; up should start") {
		t.Fatalf("empty doctor: err=%v output=%q", err, stdout.String())
	}

	stdout.Reset()
	finding := devstack.Finding{Side: "hub", Level: "blocking", Message: "Compose is unavailable"}
	var exit *module.ExitError
	if err := doctor(env, engine, []devstack.Finding{finding}, "shop", true); !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("blocking doctor error = %v", err)
	}
	if !strings.Contains(stdout.String(), `"blocking": true`) || !strings.Contains(stdout.String(), "Compose is unavailable") {
		t.Fatalf("blocking JSON report = %q", stdout.String())
	}

	env.Stdout = doctorWriteError{}
	if err := doctor(env, engine, nil, "shop", true); err == nil || !strings.Contains(err.Error(), "stdout closed") {
		t.Fatalf("JSON output error = %v", err)
	}
}

func TestCheckEdgeNoHubWarningAndFixFileError(t *testing.T) {
	engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop", Environments: map[string]devstack.Environment{
		"dev": {Targets: map[string]devstack.Target{"db": {Protocol: "tcp", AddressVar: "DB_ADDR"}}},
	}}}
	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard}

	findings, err := checkEdge(t.Context(), env, &engine, devstack.Plan{}, request{Project: "shop"}, "", "", fixMode{})
	if err != nil || len(findings) != 1 || findings[0].Level != "warning" || !strings.Contains(findings[0].Message, "checked by the hub when `up` sends it") {
		t.Fatalf("empty edge preflight = %+v, %v", findings, err)
	}

	plan := devstack.Plan{Components: []devstack.Planned{{Name: "db", Kind: "remote"}}}
	findings, err = checkEdge(t.Context(), env, &engine, plan, request{Project: "shop"}, "", "", fixMode{})
	if err != nil || !devstack.Blocks(findings) {
		t.Fatalf("unfixed missing edge value = %+v, %v", findings, err)
	}

	findings, err = checkEdge(t.Context(), env, &engine, plan, request{Project: "shop"}, "", "", fixMode{file: t.TempDir() + "/missing.env"})
	if err == nil || !strings.Contains(err.Error(), "missing.env") || !devstack.Blocks(findings) {
		t.Fatalf("missing repair file = %+v, %v", findings, err)
	}
}

func TestCheckEdgeSkipsEmptyRepairValue(t *testing.T) {
	engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop", Environments: map[string]devstack.Environment{
		"dev": {Targets: map[string]devstack.Target{"db": {Protocol: "tcp", AddressVar: "DB_ADDR"}}},
	}}}
	plan := devstack.Plan{Components: []devstack.Planned{{Name: "db", Kind: "remote"}}}
	file := filepath.Join(t.TempDir(), "empty.env")
	if err := os.WriteFile(file, []byte("DB_ADDR=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := checkEdge(t.Context(), &module.Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader("")}, &engine, plan, request{Project: "shop"}, "", "", fixMode{file: file})
	if err != nil || !devstack.Blocks(findings) {
		t.Fatalf("empty repair value = %+v, %v", findings, err)
	}
}
