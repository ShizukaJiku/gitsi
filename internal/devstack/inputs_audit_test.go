package devstack

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The guard holds whatever case the manifest writes the private values file in: Windows opens the same file.
func TestBundleRefusesThePrivateFileWhateverItsCase(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"devstack.yml": "manifest", "config/dev.private.json": "{}"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := Manifest{Files: []string{"config"}, Environments: map[string]Environment{"dev": {Private: "config/Dev.private.json"}}}
	var out bytes.Buffer
	err := Bundle(filepath.Join(dir, "devstack.yml"), m, &out)
	if err == nil || !strings.Contains(err.Error(), "cannot be bundled") {
		t.Fatalf("%v", err)
	}
}

// A link inside a folder that is moved is left behind: the user is told which.
func TestMovedFilesNamesTheLinksLeftBehind(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	link := filepath.Join(root, "linked")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("junctions are not available: %v %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	_, _, links, err := movedFiles(root, info)
	if err != nil || len(links) != 1 || links[0] != "linked" {
		t.Fatalf("%q %v", links, err)
	}
}

// Maven takes the first proxy that matches: the build's goes before whatever the installation already declares.
func TestBuildProxyComesFirst(t *testing.T) {
	const p = "<proxy>P</proxy>"
	for doc, want := range map[string]string{
		"<settings><proxies><proxy>own</proxy></proxies></settings>": "<settings><proxies>" + p + "<proxy>own</proxy></proxies></settings>",
		"<settings><proxies/></settings>":                            "<settings><proxies>" + p + "</proxies></settings>",
	} {
		if got := addMavenProxies(doc, p); got != want {
			t.Errorf("%s: %s", doc, got)
		}
	}
	for doc, want := range map[string]bool{
		"<settings><proxies><proxy><host>own</host></proxy></proxies></settings>":               true,
		"<settings><proxies><proxy><active>false</active></proxy></proxies></settings>":         false,
		"<settings><!-- <proxies><proxy/></proxies> --><mirrors><mirror/></mirrors></settings>": false,
	} {
		if activeMavenProxy([]byte(doc)) != want {
			t.Errorf("activeMavenProxy(%s) != %v", doc, want)
		}
	}
}
