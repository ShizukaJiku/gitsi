package clipboard

import "testing"

func TestLocalFiles(t *testing.T) {
	c, err := parseFiles("# copied\r\nfile:///tmp/a%20b\r\nfile://localhost/var/x\r\n")
	if err != nil || len(c.Files) != 2 || c.Files[0] != "/tmp/a b" || c.Files[1] != "/var/x" {
		t.Fatal(c, err)
	}
	for _, bad := range []string{"file://remote/tmp/x", "https://example.com/file", "file:relative", "file:///tmp/a%00b"} {
		if _, err := parseFiles(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
