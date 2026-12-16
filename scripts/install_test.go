// Package scripts tests the install scripts of the releases by running them as a user does, against a local copy of a release.
package scripts

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// The program the fake release carries is this test binary, which then only says its version.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("gitsi 9.9.9 (test)")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "wait" { // a gitsi in use
		time.Sleep(2 * time.Minute)
		return
	}
	testhome.Run(m)
}

const testKey = `HKCU:\Software\gitsi-install-test`

// release serves the script and a release 9.9.9 for this system, with the address and the registry key of the script replaced.
func release(t *testing.T, sum string) (url string) {
	self, err := os.ReadFile(must(t)(os.Executable()))
	if err != nil {
		t.Fatal(err)
	}
	script, archive := "install.sh", fmt.Sprintf("gitsi-9.9.9-%s-%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	var pack bytes.Buffer
	if runtime.GOOS == "windows" {
		script, archive = "install.ps1", "gitsi-9.9.9-windows-"+runtime.GOARCH+".zip"
		z := zip.NewWriter(&pack)
		w, _ := z.Create("gitsi.exe")
		w.Write(self)
		z.Close()
	} else {
		gz := gzip.NewWriter(&pack)
		w := tar.NewWriter(gz)
		w.WriteHeader(&tar.Header{Name: "gitsi", Mode: 0o755, Size: int64(len(self))})
		w.Write(self)
		w.Close()
		gz.Close()
	}
	if sum == "" {
		sum = fmt.Sprintf("%x", sha256.Sum256(pack.Bytes()))
	}
	source, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	text := string(source)
	for old, replacement := range map[string]string{"'https://github.com/ShizukaJiku/gitsi/releases'": "'" + srv.URL + "'", `'HKCU:\Environment'`: "'" + testKey + "'"} {
		if runtime.GOOS != "windows" && strings.Contains(old, "HKCU") {
			continue
		}
		if strings.Count(text, old) != 1 {
			t.Fatalf("%s must hold %s once: otherwise this test would touch the real one", script, old)
		}
		text = strings.Replace(text, old, replacement, 1)
	}
	serve := func(path string, body []byte) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream") // as GitHub does
			w.Write(body)
		})
	}
	sums := []byte(strings.Repeat("0", 64) + "  gitsi-9.9.9-plan9-mips.zip\n" + sum + "  " + archive + "\n")
	serve("/latest/download/"+script, []byte(text))
	serve("/latest/download/SHA256SUMS.txt", sums)
	serve("/download/v9.9.9/SHA256SUMS.txt", sums)
	serve("/download/v9.9.9/"+archive, pack.Bytes())
	return srv.URL + "/latest/download/" + script
}

func must(t *testing.T) func(string, error) string {
	return func(s string, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// powershell runs a command in Windows PowerShell with the execution policy of a new Windows.
func powershell(t *testing.T, command string) (string, error) {
	cmd := procx.Background(winps.Command(t.Context(), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Restricted", "-Command", command))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// install runs the line the README gives, and returns what it printed and where gitsi goes.
func install(t *testing.T, url string) (out, program string, err error) {
	if runtime.GOOS == "windows" {
		out, err = powershell(t, "irm "+url+" | iex; gitsi version")
		return out, filepath.Join(os.Getenv("LOCALAPPDATA"), "gitsi", "bin", "gitsi.exe"), err
	}
	b, err := exec.CommandContext(t.Context(), "sh", "-c", "curl -fsSL "+url+" | sh").CombinedOutput()
	return string(b), filepath.Join(os.Getenv("HOME"), ".local", "bin", "gitsi"), err
}

func setup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("GITSI_VERSION", "")
	if runtime.GOOS != "windows" {
		return
	}
	system := filepath.Join(os.Getenv("SystemRoot"), "System32")
	t.Setenv("PATH", system+";"+filepath.Join(system, "WindowsPowerShell", "v1.0")) // without the gitsi this machine may have
	reset := "Remove-Item -LiteralPath '" + testKey + "' -Recurse -ErrorAction SilentlyContinue; exit 0"
	t.Cleanup(func() {
		_ = procx.Background(winps.Command(context.Background(), "-NoProfile", "-Command", reset)).Run()
	})
	if out, err := powershell(t, "New-Item -Path '"+testKey+"' -Force | Out-Null; Set-ItemProperty -LiteralPath '"+testKey+`' -Name Path -Value '%USERPROFILE%\tools' -Type ExpandString`); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestInstallAndUpdate(t *testing.T) {
	setup(t)
	url := release(t, "")
	for _, version := range []string{"", "9.9.9", "v9.9.9"} { // the second and third replace the first
		t.Setenv("GITSI_VERSION", version)
		out, program, err := install(t, url)
		if err != nil || !strings.Contains(out, "Installed: gitsi 9.9.9 (test)") {
			t.Fatalf("version %q: %v\n%s", version, err, out)
		}
		if runtime.GOOS == "windows" && strings.Count(out, "gitsi 9.9.9 (test)") != 2 {
			t.Errorf("this same console must find it:\n%s", out)
		}
		left, _ := os.ReadDir(filepath.Dir(program))
		if len(left) != 1 || left[0].Name() != filepath.Base(program) {
			t.Errorf("the folder must hold only gitsi: %v", left)
		}
	}
	if runtime.GOOS != "windows" {
		return
	}
	raw, err := powershell(t, "(Get-Item -LiteralPath '"+testKey+"').GetValue('Path', '', 'DoNotExpandEnvironmentNames')")
	if want := `%USERPROFILE%\tools;` + filepath.Join(os.Getenv("LOCALAPPDATA"), "gitsi", "bin"); err != nil || strings.TrimSpace(raw) != want {
		t.Errorf("PATH: %q, want %q (%v)", raw, want, err)
	}
}

// Windows does not let a running program be overwritten: the tray is usually open while gitsi is updated.
func TestInstallReplacesARunningProgram(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows locks a running program")
	}
	setup(t)
	program := filepath.Join(os.Getenv("LOCALAPPDATA"), "gitsi", "bin", "gitsi.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(must(t)(os.Executable()))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, self, 0o755); err != nil {
		t.Fatal(err)
	}
	running := procx.Background(exec.Command(program, "wait"))
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Process.Kill(); _ = running.Wait() })
	if out, _, err := install(t, release(t, "")); err != nil || !strings.Contains(out, "Installed: gitsi 9.9.9 (test)") {
		t.Fatalf("%v\n%s", err, out)
	}
	if aside, _ := filepath.Glob(program + ".old-*"); len(aside) != 1 {
		t.Errorf("the running one must wait aside: %v", aside)
	}
}

// A download that is not what the release published never replaces the gitsi there was.
func TestInstallRefusesAnotherSHA256(t *testing.T) {
	setup(t)
	url := release(t, strings.Repeat("a", 64))
	_, program, _ := install(t, url)
	if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, _ := install(t, url)
	if !strings.Contains(strings.Join(strings.Fields(out), " "), "does not match") {
		t.Errorf("it must say why:\n%s", out)
	}
	if b, _ := os.ReadFile(program); string(b) != "previous" {
		t.Error("the previous gitsi was replaced")
	}
}
