package safe

import (
	"strings"
	"testing"
)

func TestName(t *testing.T) {
	for _, ok := range []string{"my-service-api", "repo_1", "a.b"} {
		if err := Name("n", ok); err != nil {
			t.Errorf("%q must be valid: %v", ok, err)
		}
	}
	// a leading dash would turn the ssh target ("-oX@host") into an option
	for _, bad := range []string{"", "a b", "x';calc", "..", ".", "a/b", "a$b", "a\"b", "-x", "-oProxyCommand", "--"} {
		if Name("n", bad) == nil {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestHost(t *testing.T) {
	for _, ok := range []string{"192.168.1.7", "hub-pc", "hub.lan", "fe80::1", "::1", "my_host"} {
		if err := Host(ok); err != nil {
			t.Errorf("%q must be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-oProxyCommand", "-x", "a b", "a;b", "a'b", "a=b", strings.Repeat("h", 254)} {
		if Host(bad) == nil {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestBranchAndPath(t *testing.T) {
	if Branch("feature/x-1") != nil || Branch("a..b") == nil || Branch("a;b") == nil {
		t.Error("wrong branch validation")
	}
	// 8.3 short names (C:/Users/RUNNER~1) are common in TEMP and profile paths: the tilde is literal inside the path
	for _, ok := range []string{"C:/Users/user/repos", "C:/Users/RUNNER~1/AppData/Local/Temp/x", "C:/PROGRA~1/gitsi"} {
		if err := Path("p", ok); err != nil {
			t.Errorf("valid path rejected: %v", err)
		}
	}
	// a leading tilde is PowerShell's home folder, not a literal path
	for _, bad := range []string{"C:/a'b", "C:/a;b", "C:/../x", "C:/a$b", "~/x", "~"} {
		if Path("p", bad) == nil {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestFileName(t *testing.T) {
	for _, ok := range []string{"report.pdf", "my folder", "text", "a-b_c.tar", "COM10", "COMX", strings.Repeat("x", 120)} {
		if err := FileName(ok); err != nil {
			t.Errorf("%q should be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "con", "NUL.txt", "a:b", "x*", "end.", "end ", "a\nb", strings.Repeat("x", 121),
		"COM1", "com9.txt", "LPT1", "lpt9.log"} {
		if FileName(bad) == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// An origin URL comes from the edge's user, or from a file the hub suggested: git must never read it as an option, run a
// transport helper (ext::) or reach something local (file://, a path) that would then travel to the hub.
func TestGitURL(t *testing.T) {
	for _, ok := range []string{
		"https://github.com/acme/app.git", "https://gitlab.example.com/group/sub/app", "https://git.example.com:8443/a/b.git",
		"https://user@github.com/acme/app.git", "ssh://git@github.com/acme/app.git", "ssh://git@host.example:2222/a/b.git",
		"git@github.com:acme/app.git", "git@ssh.dev.azure.com:v3/org/project/repo",
	} {
		if err := GitURL(ok); err != nil {
			t.Errorf("%q should be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "-u", "--upload-pack=calc", "ext::sh -c calc", "fd::17", "file:///C:/repo", "file://server/share",
		`C:\repo`, "C:/repo", "/srv/repo", "./repo", `\server\share\repo`, "http://github.com/acme/app.git",
		"https://-oProxy/a", "https:///a", "https://github.com", "https://github.com/", "ssh://-oProxyCommand=calc/a",
		"ssh://-u@host/a", "git@-oProxy:a", "-oProxy@host:a", "git@host:-a", "git@host:", "https://github.com/a b",
		"https://github.com/a\nb", "https://github.com/a'b", "git@host:a::b",
	} {
		if GitURL(bad) == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// The limit counts characters, not bytes, up to what a Linux file name holds.
func TestFileNameLength(t *testing.T) {
	for _, n := range []int{40, 41, 80} {
		if err := FileName(strings.Repeat("\u6f22", n)); err != nil {
			t.Errorf("%d CJK characters: %v", n, err)
		}
	}
	if err := FileName(strings.Repeat("\u6f22", 81)); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("243 bytes: %v", err)
	}
}

func TestBranchFollowsGit(t *testing.T) {
	for _, ok := range []string{"main", "release/1.2", "user/fix-3", "release/v1+beta", "user@fix", "fix#12", "a,b=c", "correcci\u00f3n"} {
		if err := Branch(ok); err != nil {
			t.Errorf("%q must be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "@", "-x", "--orphan", "-D", "+main", "/a", "feature/", "a//b", "a.", "x.lock", "x.lock/y", ".x", "a/.x",
		"a..b", "a@{1}", "a b", "a'b", "a\"b", "a$b", "a`b", "a;b", "a&b", "a|b", "a\\b", "a\u2019b", "a\nb"} {
		if Branch(bad) == nil {
			t.Errorf("%q must be invalid", bad)
		}
	}
	if err := Branch("a$b"); err == nil || !strings.Contains(err.Error(), `"$"`) {
		t.Errorf("the error must name the character: %v", err)
	}
}

func TestPathAcceptsOrdinaryFolders(t *testing.T) {
	for _, ok := range []string{"C:/Program Files (x86)/app", "C:/Users/Jos\u00e9/repos", "D:/proyectos/a\u00f1o", "/home/me/a+b", "/home/me/a@b", "D:/a,b"} {
		if err := Path("p", ok); err != nil {
			t.Errorf("%q must be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{`C:/a"b`, "C:/a`b", "C:/a$b", "C:/a;b", "C:/a&b", "C:/a|b", "C:/a\nb", "C:/a\u2019b", ""} {
		if Path("p", bad) == nil {
			t.Errorf("%q must be invalid", bad)
		}
	}
}
