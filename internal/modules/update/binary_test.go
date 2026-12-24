package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// The hub publishes each gitsi where its header says it runs, and answers each edge with the one for its system; an arm64
// Windows edge also takes the amd64 one. A request cannot name a folder, and a missing platform says how to publish it.
func TestHubPublishesAndServesOneBinaryPerPlatform(t *testing.T) {
	home := filepath.ToSlash(t.TempDir())
	self, _ := os.Executable()
	lines, err := publishPlatforms(home, self, []string{self})
	if err != nil || len(lines) != 2 {
		t.Fatalf("%v %v", lines, err)
	}
	if _, err := publishPlatforms(home, self, []string{filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("a file that is not an executable is refused")
	}
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, home
	env := &module.Env{Config: cfg}
	ask := func(goos, goarch string) (binaryResult, error) {
		raw, _ := json.Marshal(binaryArgs{OS: goos, Arch: goarch})
		got, err := hubBinary(context.Background(), env, raw, nil)
		r, _ := got.(binaryResult)
		return r, err
	}
	want, _ := install.FileSHA256(self)
	r, err := ask(runtime.GOOS, runtime.GOARCH)
	if err != nil || r.SHA256 != want || r.Path != platformPath(home, runtime.GOOS, runtime.GOARCH) || r.Size <= 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		if r, err := ask("windows", "arm64"); err != nil || !strings.Contains(r.Path, "windows-amd64") {
			t.Fatalf("an arm64 Windows edge runs the amd64 one: %+v %v", r, err)
		}
	}
	if _, err := ask("plan9", "mips"); err == nil {
		t.Fatal("no binary for that platform")
	} else if fe, ok := fault.As(err); !ok || fe.Kind != fault.HubBinary || !strings.Contains(fe.Hint, "update -publish") {
		t.Fatalf("%v", err)
	}
	for _, bad := range [][2]string{{"../x", "amd64"}, {"windows", "a/b"}, {"", "amd64"}} {
		var he *hubop.Error
		if _, err := ask(bad[0], bad[1]); !asHubErr(err, &he) || he.Code != hubop.CodeInvalid {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A hub set up with setup hub has only <home>/gitsi.exe: an edge of the hub's own platform gets that one.
func TestHubServesItsSetupBinaryForItsOwnPlatform(t *testing.T) {
	home := filepath.ToSlash(t.TempDir())
	self, _ := os.Executable()
	b, err := os.ReadFile(self)
	if err != nil || os.WriteFile(filepath.Join(home, exeName(runtime.GOOS)), b, 0o755) != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, home
	raw, _ := json.Marshal(binaryArgs{OS: runtime.GOOS, Arch: runtime.GOARCH})
	got, err := hubBinary(context.Background(), &module.Env{Config: cfg}, raw, nil)
	if r, _ := got.(binaryResult); err != nil || r.Path != home+"/"+exeName(runtime.GOOS) {
		t.Fatalf("%+v %v", got, err)
	}
	old := platformPath(home, runtime.GOOS, runtime.GOARCH) // from when this machine was the hub before
	if err := errors.Join(os.MkdirAll(filepath.Dir(old), 0o755), os.WriteFile(old, []byte("older"), 0o755)); err != nil {
		t.Fatal(err)
	}
	got, err = hubBinary(context.Background(), &module.Env{Config: cfg}, raw, nil)
	if r, _ := got.(binaryResult); err != nil || r.Path != home+"/"+exeName(runtime.GOOS) {
		t.Fatalf("an older copy: %+v %v", got, err)
	}
	raw, _ = json.Marshal(binaryArgs{OS: "plan9", Arch: runtime.GOARCH})
	if _, err := hubBinary(context.Background(), &module.Env{Config: cfg}, raw, nil); err == nil {
		t.Fatal("another system never gets the hub's own binary")
	}
}

func asHubErr(err error, he **hubop.Error) bool {
	e, ok := err.(*hubop.Error)
	*he = e
	return ok
}

func TestPlatformOfReadsTheHeader(t *testing.T) {
	self, _ := os.Executable()
	if goos, goarch, err := platformOf(self); err != nil || goos != runtime.GOOS || goarch != runtime.GOARCH {
		t.Fatalf("%s/%s %v", goos, goarch, err)
	}
}
