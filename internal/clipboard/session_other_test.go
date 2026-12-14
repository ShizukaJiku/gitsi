//go:build !windows && !darwin

package clipboard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDesktopClipboardSessionFormatNegotiation(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	install := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	install("wl-paste", `
if [ "$1" = "--list-types" ]; then
    [ "$GITSI_TEST_QUERY_FAILURE" != "yes" ] || exit 3
    printf '%s' "$GITSI_TEST_CLIP_FORMATS"
else
    [ "$1" = "--no-newline" ] && [ "$2" = "--type" ] && [ "$3" = "$GITSI_TEST_CLIP_EXPECTED_FORMAT" ] || exit 4
    [ "$GITSI_TEST_READ_FAILURE" != "yes" ] || exit 5
    printf '%s' "$GITSI_TEST_CLIP_DATA"
fi
`)
	install("xclip", `
[ "$1" = "-selection" ] && [ "$2" = "clipboard" ] && [ "$3" = "-out" ] && [ "$4" = "-target" ] || exit 4
if [ "$5" = "TARGETS" ]; then
    printf '%s' "$GITSI_TEST_CLIP_FORMATS"
else
    [ "$5" = "$GITSI_TEST_CLIP_EXPECTED_FORMAT" ] || exit 4
    printf '%s' "$GITSI_TEST_CLIP_DATA"
fi
`)
	for _, tc := range []struct {
		name, wayland, formats, chosen, raw string
		want                                Content
		queryFailure, readFailure           bool
		wantErr                             error
	}{
		{name: "files before image or text", wayland: "fake", formats: "UTF8_STRING\nimage/png\ntext/uri-list", chosen: "text/uri-list",
			raw: "file:///home/user/test%20file.txt\r\n", want: Content{Kind: Files, Files: []string{"/home/user/test file.txt"}}},
		{name: "PNG with mixed-case advertisement", wayland: "fake", formats: "text/plain IMAGE/PNG", chosen: "IMAGE/PNG",
			raw: "fixture data", want: Content{Kind: Image, PNG: []byte("fixture data")}},
		{name: "X11 UTF-8", formats: "STRING UTF8_STRING", chosen: "UTF8_STRING", raw: "note", want: Content{Kind: Text, Text: "note"}},
		{name: "unsupported format", wayland: "fake", formats: "application/unknown", wantErr: ErrEmpty},
		{name: "empty text", wayland: "fake", formats: "text/plain", chosen: "text/plain", wantErr: ErrEmpty},
		{name: "list formats fails", wayland: "fake", queryFailure: true},
		{name: "reading chosen format fails", wayland: "fake", formats: "text/plain", chosen: "text/plain", readFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WAYLAND_DISPLAY", tc.wayland)
			t.Setenv("GITSI_TEST_CLIP_FORMATS", tc.formats)
			t.Setenv("GITSI_TEST_CLIP_EXPECTED_FORMAT", tc.chosen)
			t.Setenv("GITSI_TEST_CLIP_DATA", tc.raw)
			t.Setenv("GITSI_TEST_QUERY_FAILURE", "")
			t.Setenv("GITSI_TEST_READ_FAILURE", "")
			if tc.queryFailure {
				t.Setenv("GITSI_TEST_QUERY_FAILURE", "yes")
			}
			if tc.readFailure {
				t.Setenv("GITSI_TEST_READ_FAILURE", "yes")
			}
			got, err := readSystemClipboard(t.Context())
			if tc.queryFailure || tc.readFailure {
				if err == nil || tc.queryFailure && !strings.Contains(err.Error(), "query clipboard formats") {
					t.Fatalf("read failure returned %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) || got.Kind != tc.want.Kind || got.Text != tc.want.Text ||
				!slices.Equal(got.PNG, tc.want.PNG) || !slices.Equal(got.Files, tc.want.Files) {
				t.Fatalf("got %+v, %v; want %+v, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestDesktopClipboardSessionWritesNativeMIMEAndData(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	payload := filepath.Join(root, "written")
	t.Setenv("GITSI_TEST_CLIP_CAPTURE", payload)
	for name, args := range map[string]string{
		"wl-copy": `[ "$1" = "--type" ] && [ "$2" = "$GITSI_TEST_CLIP_EXPECTED_FORMAT" ]`,
		"xclip":   `[ "$1" = "-selection" ] && [ "$2" = "clipboard" ] && [ "$3" = "-in" ] && [ "$4" = "-target" ] && [ "$5" = "$GITSI_TEST_CLIP_EXPECTED_FORMAT" ]`,
	} {
		script := "#!/bin/sh\n" + args + " || exit 3\ncat > \"$GITSI_TEST_CLIP_CAPTURE\"\n"
		if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, wayland, mime, want string
		content                   Content
	}{
		{name: "text on X11", mime: "text/plain;charset=utf-8", content: Content{Kind: Text, Text: "note"}, want: "note"},
		{name: "PNG on Wayland", wayland: "fake", mime: "image/png", content: Content{PNG: []byte("fixture"), Files: []string{"/tmp/not-selected"}}, want: "fixture"},
		{name: "escaped file list", wayland: "fake", mime: "text/uri-list", content: Content{Files: []string{"/tmp/has space.txt", "/tmp/#report"}}, want: "file:///tmp/has%20space.txt\r\nfile:///tmp/%23report\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WAYLAND_DISPLAY", tc.wayland)
			t.Setenv("GITSI_TEST_CLIP_EXPECTED_FORMAT", tc.mime)
			if err := writeSystemClipboard(t.Context(), tc.content); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(payload); err != nil || string(got) != tc.want {
				t.Fatalf("clipboard bytes %q, want %q, error %v", got, tc.want, err)
			}
		})
	}
	if err := writeSystemClipboard(t.Context(), Content{Files: []string{"relative.txt"}}); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative path returned %v", err)
	}
	if err := writeSystemClipboard(t.Context(), Content{}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty write returned %v", err)
	}
}
