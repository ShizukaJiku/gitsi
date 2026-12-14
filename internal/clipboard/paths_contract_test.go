package clipboard

import (
	"errors"
	"testing"
)

func TestParseFilesAcceptsLocalhostAndRejectsRemoteOrMalformedURIs(t *testing.T) {
	got, err := parseFiles("# copied files\r\nfile:///C:/folder/a%20b.txt\nfile://localhost/tmp/caf%C3%A9.png\n")
	if err != nil || got.Kind != Files || len(got.Files) != 2 || got.Files[0] != "/C:/folder/a b.txt" || got.Files[1] != "/tmp/café.png" {
		t.Fatalf("parseFiles = %+v, %v", got, err)
	}
	if _, err := parseFiles("\n# no paths\r\n"); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty file list error = %v", err)
	}
	for _, uri := range []string{
		"file://remote/share/file.txt",
		"file://user@localhost/tmp/file.txt",
		"file:relative.txt",
		"https://example.test/file.txt",
		"file:///tmp/%00bad",
		"file:///tmp/%zz",
	} {
		if _, err := parseFiles(uri); err == nil {
			t.Errorf("parseFiles accepted %q", uri)
		}
	}
}
