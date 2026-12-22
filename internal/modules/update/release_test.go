package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

// pack makes a release archive as scripts/build.ps1 does: .zip for Windows, .tar.gz for the rest.
func pack(goos, content string) []byte {
	var b bytes.Buffer
	if goos == "windows" {
		z := zip.NewWriter(&b)
		for name, text := range map[string]string{"README.md": "read me", "gitsi.exe": content} {
			w, _ := z.Create(name)
			w.Write([]byte(text))
		}
		z.Close()
		return b.Bytes()
	}
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for _, f := range [][2]string{{"README.md", "read me"}, {"gitsi", content}} {
		w.WriteHeader(&tar.Header{Name: f[0], Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(f[1]))})
		w.Write([]byte(f[1]))
	}
	w.Close()
	gz.Close()
	return b.Bytes()
}

// hubWithRelease is a hub on 4.0.9 with its executable (old) and a server with the release 4.0.10. tamper changes the archives
// after their sums were taken.
func hubWithRelease(t *testing.T, tamper bool) (env *module.Env, out *bytes.Buffer, self, home string) {
	env, out, self, _ = setup(t, "old", "x")
	home = filepath.ToSlash(filepath.Join(t.TempDir(), "hub[1]")) // brackets: the home is no pattern
	env.Config.Role, env.Config.Home, env.LayoutFn = config.RoleHub, home, nil
	mux := http.NewServeMux()
	var sums strings.Builder
	other, program := otherSystem()
	for _, goos := range []string{"windows", "linux", "darwin"} {
		for _, arch := range []string{"amd64", "arm64"} {
			ext := ".tar.gz"
			if goos == "windows" {
				ext = ".zip"
			}
			name, body := "gitsi-4.0.10-"+goos+"-"+arch+ext, pack(goos, "new "+goos+"-"+arch)
			if goos == other && arch == "arm64" {
				body = pack(goos, program)
			}
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(body), name)
			if tamper {
				body = pack(goos, "tampered")
			}
			mux.HandleFunc("/download/v4.0.10/"+name, func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
		}
	}
	mux.HandleFunc("/latest/download/SHA256SUMS.txt", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(sums.String())) })
	srv := httptest.NewServer(mux)
	url, v := releases, version.Version
	releases, version.Version = srv.URL, "4.0.9"
	t.Cleanup(func() { srv.Close(); releases, version.Version = url, v })
	return env, out, self, home
}

func content(p string) string {
	b, _ := os.ReadFile(filepath.FromSlash(p))
	return string(b)
}

// otherSystem is a system that is never this machine's, and the header of an arm64 program for it.
func otherSystem() (goos, program string) {
	b := make([]byte, 128)
	if runtime.GOOS == "linux" {
		binary.LittleEndian.PutUint16(b, pe.IMAGE_FILE_MACHINE_ARM64) // a PE without its DOS part
		return "windows", string(b)
	}
	copy(b, "\x7fELF\x02\x01\x01") // 64 bits, little endian
	binary.LittleEndian.PutUint16(b[16:], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(b[18:], uint16(elf.EM_AARCH64))
	binary.LittleEndian.PutUint32(b[20:], 1) // version
	return "linux", string(b)
}

func TestHubInstallsTheLatestReleaseAndPublishesIt(t *testing.T) {
	env, out, self, home := hubWithRelease(t, false)
	if err := updateHub(context.Background(), env, self, false); err != nil {
		t.Fatal(err)
	}
	want := "new " + runtime.GOOS + "-" + runtime.GOARCH
	for _, p := range []string{self, home + "/" + exeName(runtime.GOOS), platformPath(home, runtime.GOOS, runtime.GOARCH)} {
		if got := content(p); got != want {
			t.Errorf("%s holds %q, not %q", p, got, want)
		}
	}
	if !strings.Contains(out.String(), "gitsi 4.0.9 -> 4.0.10") {
		t.Fatalf("it must say both versions: %s", out)
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatalf("the download remained: %v", left)
	}
}

// Another system's gitsi that the hub publishes is brought too: its edges would otherwise stay on the old version. One it does not
// publish is not downloaded.
func TestHubBringsTheOtherSystemsItPublishes(t *testing.T) {
	env, _, self, home := hubWithRelease(t, false)
	goos, program := otherSystem()
	p := filepath.FromSlash(platformPath(home, goos, "arm64"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := updateHub(context.Background(), env, self, false); err != nil {
		t.Fatal(err)
	}
	if content(p) != program {
		t.Fatalf("%s was not brought: %q", p, content(p))
	}
	if dirs, _ := os.ReadDir(filepath.Join(filepath.FromSlash(home), "bin")); len(dirs) != 2 {
		t.Fatalf("only this system and the one already published: %v", dirs)
	}
}

func TestHubRefusesAReleaseThatDoesNotMatchItsSums(t *testing.T) {
	env, _, self, home := hubWithRelease(t, true)
	if err := updateHub(context.Background(), env, self, false); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("%v", err)
	}
	if content(self) != "old" || content(home+"/"+exeName(runtime.GOOS)) != "" {
		t.Fatal("nothing may be replaced nor published")
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatalf("the download remained: %v", left)
	}
}

func TestHubRefusesAReleaseItCannotRun(t *testing.T) {
	env, _, self, _ := hubWithRelease(t, false)
	checkBinary = func(string) error { return errors.New("another processor") }
	if err := updateHub(context.Background(), env, self, false); err == nil || !strings.Contains(err.Error(), "cannot run") || content(self) != "old" {
		t.Fatalf("%v", err)
	}
}

// Everything is published again when it is up to date: an earlier update may have been cut before publishing.
func TestHubUpToDatePublishesAgain(t *testing.T) {
	env, out, self, home := hubWithRelease(t, false)
	version.Version = "4.0.10"
	want := "new " + runtime.GOOS + "-" + runtime.GOARCH
	if err := os.WriteFile(self, []byte(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := updateHub(context.Background(), env, self, false); err != nil || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("%v %s", err, out)
	}
	if content(home+"/"+exeName(runtime.GOOS)) != want || content(platformPath(home, runtime.GOOS, runtime.GOARCH)) != want {
		t.Fatal("it was not published")
	}
}

// watch announces the change of <home>/gitsi.exe, so an edge's copy must already be there when that one changes: when the copies
// cannot be published, it does not change, even if it is the executable that runs.
func TestHubPublishesTheEdgesCopiesBeforeItsOwn(t *testing.T) {
	env, _, _, home := hubWithRelease(t, false)
	self := filepath.FromSlash(home + "/" + exeName(runtime.GOOS))
	if err := os.MkdirAll(filepath.Dir(self), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(self, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	block := filepath.FromSlash(home + "/bin") // a file where the folder of the copies goes
	if err := os.WriteFile(block, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := updateHub(context.Background(), env, self, false); err == nil || content(self) != "old" {
		t.Fatalf("%v, it holds %q", err, content(self))
	}
	if err := publishSelf(context.Background(), env, os.Args[0], nil); err == nil || content(self) != "old" {
		t.Fatalf("-publish: %v", err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if err := updateHub(context.Background(), env, self, false); err != nil || !strings.HasPrefix(content(self), "new ") {
		t.Fatalf("%v, it holds %q", err, content(self))
	}
}

func TestHubSaysWhichPublishedSystemTheReleaseLacks(t *testing.T) {
	env, out, self, home := hubWithRelease(t, false)
	p := filepath.FromSlash(platformPath(home, "plan9", "amd64"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := updateHub(context.Background(), env, self, false); err != nil || !strings.Contains(out.String(), "no gitsi for plan9-amd64") {
		t.Fatalf("%v %s", err, out)
	}
}

func TestCompareVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"4.0.9", "4.0.10", -1}, {"4.1.0", "4.1.0", 0}, {"5.0.0", "4.9.9", 1},
		{"4.1.0-rc1", "4.1.0", -1}, {"4.2.0-rc1", "4.1.0", 1}, {"4.2.0+local", "4.1.0", 1}, {"4.1.0+local", "4.1.0", 0}, {"0.0.0-dev", "4.1.0", -1},
	} {
		if got := compareVersion(c.a, c.b); got != c.want {
			t.Errorf("%s and %s: %d, not %d", c.a, c.b, got, c.want)
		}
	}
}

func TestHubCheckAndVersionsThatNeedNoUpdate(t *testing.T) {
	for _, c := range []struct {
		have      string
		check     bool
		says      string
		published bool
	}{
		{"4.0.9", true, "The latest release is gitsi 4.0.10; this machine has 4.0.9.", false},
		{"4.0.10", true, "gitsi is up to date.", false},
		{"4.0.10", false, "another build of 4.0.10", false},
		{"4.1.0", false, "newer than the latest release", false},
	} {
		env, out, self, home := hubWithRelease(t, false)
		version.Version = c.have
		if err := updateHub(context.Background(), env, self, c.check); err != nil {
			t.Fatal(err)
		}
		published := content(home+"/"+exeName(runtime.GOOS)) == "old"
		if !strings.Contains(out.String(), c.says) || content(self) != "old" || published != c.published {
			t.Errorf("%+v: published %v, %s", c, published, out)
		}
	}
	env, out, self, _ := hubWithRelease(t, false)
	env.JSON = true
	if err := updateHub(context.Background(), env, self, true); err != nil || !strings.Contains(out.String(), `"up_to_date": false`) {
		t.Fatalf("%v %s", err, out)
	}
}
