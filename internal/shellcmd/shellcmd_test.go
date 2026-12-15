package shellcmd

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

type result struct {
	out, err string
	exit     int
}

func run(t *testing.T, shell, dir, script string) result {
	t.Helper()
	cmd, err := Command(shell, script)
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	do, de := NewDecoder(&out), NewDecoder(&errb)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, do, de
	err = procx.Background(cmd).Run()
	_, _ = do.Close(), de.Close()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s %q: %v", shell, script, err)
	}
	return result{out.String(), errb.String(), cmd.ProcessState.ExitCode()}
}

func TestShells(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "carpeta con ñandú")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "here.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	type check struct {
		name, script string
		exit         int
		out, err     string // contained; "" is not checked
	}
	posix := []check{
		{"ok", "echo hi", 0, "hi\n", ""},
		{"exit", "echo before; exit 7", 7, "before\n", ""},
		{"native failure", "ls /no/such/path", -1, "", "no/such/path"},
		{"stderr", "echo bad >&2", 0, "", "bad\n"},
		{"accents", "echo 'áéíóú ñ €'", 0, "áéíóú ñ €\n", ""},
		{"quotes", `echo "a  b" 'c "d"'`, 0, `a  b c "d"`, ""},
		{"multiline", "for i in 1 2; do\n  echo $i\ndone # end", 0, "1\n2\n", ""},
		{"backslashes", `printf '%s|' '\' '\\' '\\\' '\"' "\\"`, 0, `\|\\|\\\|\"|\|`, ""},
		{"one word", `'*'`, 127, "", "*"},
		{"glob and cwd", "echo *.txt", 0, "here.txt\n", ""},
		{"pipe", "printf 'b\\na\\n' | sort", 0, "a\nb\n", ""},
	}
	shells := map[string][]check{
		"sh": posix, "bash": posix,
		"powershell": {
			{"ok", "'hi'", 0, "hi\n", ""},
			{"exit", "'before'; exit 7", 7, "before\n", ""},
			{"native failure", "cmd /c exit 5", 5, "", ""},
			{"cmdlet failure", `Get-Item C:\no\such\path`, 1, "", "path"},
			{"stderr", "[Console]::Error.WriteLine('bad')", 0, "", "bad\n"},
			{"accents", "'áéíóú ñ €'", 0, "áéíóú ñ €\n", ""},
			{"native accents", "cmd /c echo áéíóú ñ", 0, "áéíóú ñ\n", ""},
			{"quotes", `"a  b" + 'c "d" \ ''e'''`, 0, `a  bc "d" \ 'e'` + "\n", ""},
			{"multiline", "foreach ($i in 1, 2) {\n  $i\n} # end", 0, "1\n2\n", ""},
			{"cwd", "(Get-Location).Path; (Get-Item *.txt).Name", 0, "ñandú\nhere.txt\n", ""},
			{"pipe", "'b', 'a' | Sort-Object", 0, "a\nb\n", ""},
		},
		"cmd": {
			{"ok", "echo hi", 0, "hi\n", ""},
			{"exit", "echo before& exit 7", 7, "before\n", ""},
			{"native failure", `findstr x C:\no\such\path`, 1, "", "path"},
			{"stderr", "echo bad>&2", 0, "", "bad\n"},
			{"accents", "echo áéíóú ñ", 0, "áéíóú ñ\n", ""},
			{"quotes", `echo "a  b" & echo c`, 0, "\"a  b\" \nc\n", ""},
			{"quoted program", `"C:\Windows\System32\cmd.exe" /c echo "x y"`, 0, "\"x y\"\n", ""},
			{"cwd", "cd & dir /b *.txt", 0, "ñandú\nhere.txt\n", ""},
			{"pipe", "(echo b& echo a) | sort", 0, "a \nb \n", ""},
		},
	}
	for shell, checks := range shells {
		if runtime.GOOS != "windows" && (shell == "powershell" || shell == "cmd") {
			if _, err := Command(shell, "x"); err == nil {
				t.Errorf("%s must say it is not available here", shell)
			}
			continue
		}
		for _, c := range checks {
			t.Run(shell+"/"+c.name, func(t *testing.T) {
				got := run(t, shell, dir, c.script)
				if c.exit >= 0 && got.exit != c.exit || c.exit < 0 && got.exit == 0 {
					t.Errorf("exit %d, want %d", got.exit, c.exit)
				}
				if !strings.Contains(got.out, c.out) || !strings.Contains(got.err, c.err) {
					t.Errorf("got %+v", got)
				}
				if strings.Contains(got.out+got.err, "CLIXML") || strings.Contains(got.out, "\r") {
					t.Errorf("raw output: %+v", got)
				}
			})
		}
	}
}

func TestCommandRejectsWhatCannotRun(t *testing.T) {
	for _, c := range [][2]string{{"zsh", "x"}, {"sh", " \n"}, {"sh", "a\x00b"}} {
		if _, err := Command(c[0], c[1]); err == nil {
			t.Errorf("%q was accepted", c)
		}
	}
	if runtime.GOOS == "windows" {
		if _, err := Command("cmd", "echo 1\necho 2"); err == nil || !strings.Contains(err.Error(), "single line") {
			t.Errorf("cmd would ignore the second line: %v", err)
		}
	}
}

// WSL's bash is another system; the one to use is Git's, also when only git is on the PATH.
func TestFindPosixNeverChoosesWSL(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows has two kinds of bash")
	}
	root := t.TempDir()
	touch := func(parts ...string) string {
		path := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	system, apps := filepath.Dir(touch("Windows", "System32", "bash.exe")), filepath.Dir(touch("WindowsApps", "bash.exe"))
	git := filepath.Dir(touch("Git", "cmd", "git.exe"))
	t.Setenv("PATH", strings.Join([]string{system, apps, git}, ";"))
	if got, err := findPosix("bash"); err == nil {
		t.Fatalf("chose %s", got)
	}
	want := touch("Git", "bin", "bash.exe")
	if got, err := findPosix("bash"); err != nil || got != want {
		t.Fatalf("got %s, %v", got, err)
	}
	other := touch("tools", "bash.exe")
	t.Setenv("PATH", strings.Join([]string{system, filepath.Dir(other), git}, ";"))
	if got, _ := findPosix("bash"); got != other {
		t.Fatalf("the PATH comes first: got %s", got)
	}
}

func TestDecoder(t *testing.T) {
	text := "añ€\r\nline\n50%\rdone\r\n\r\nend ñ"
	want := "añ€\nline\n50%\rdone\n\nend ñ"
	for size := 1; size <= len(text); size++ { // cut everywhere, also in the middle of a character or a CRLF
		var out bytes.Buffer
		d := NewDecoder(&out)
		for rest := []byte(text); len(rest) > 0; rest = rest[min(size, len(rest)):] {
			if n, err := d.Write(rest[:min(size, len(rest))]); err != nil || n != min(size, len(rest)) {
				t.Fatal(n, err)
			}
		}
		_ = d.Close()
		if out.String() != want {
			t.Fatalf("size %d: %q", size, out.String())
		}
	}

	var out bytes.Buffer
	d := NewDecoder(&out)
	_, _ = d.Write([]byte("name: "))
	if out.String() != "name: " {
		t.Fatalf("an unfinished line must go on at once: %q", out.String())
	}
	_, _ = d.Write(bytes.Repeat([]byte{0xff}, maxHeld+1))
	if len(d.held) > 0 {
		t.Fatal("an endless line was kept in memory")
	}
}
