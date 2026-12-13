package clipboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// Use the session's clipboard owner. No display is required by a headless hub.
func desktopCommand(ctx context.Context, write bool, mime string) *exec.Cmd {
	command := func(name string, args ...string) *exec.Cmd {
		return procx.Background(exec.CommandContext(ctx, name, args...))
	}
	if runtime.GOOS == "darwin" {
		if write {
			return command("pbcopy")
		}
		return command("pbpaste")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if write {
			return command("wl-copy", "--type", mime)
		}
		if mime == "" {
			return command("wl-paste", "--list-types")
		}
		return command("wl-paste", "--no-newline", "--type", mime)
	}
	if write {
		return command("xclip", "-selection", "clipboard", "-in", "-target", mime)
	}
	if mime == "" {
		mime = "TARGETS"
	}
	return command("xclip", "-selection", "clipboard", "-out", "-target", mime)
}

func readDesktop(ctx context.Context) (Content, error) {
	mime := "text/plain"
	if runtime.GOOS != "darwin" {
		types, err := desktopCommand(ctx, false, "").Output()
		if err != nil {
			return Content{}, fmt.Errorf("query clipboard formats: %w", err)
		}
		mime = ""
		formats := strings.Fields(string(types))
		for _, want := range []string{"text/uri-list", "image/png", "text/plain;charset=utf-8", "UTF8_STRING", "text/plain"} {
			for _, f := range formats {
				if strings.EqualFold(want, f) {
					mime = f
					break
				}
			}
			if mime != "" {
				break
			}
		}
		if mime == "" {
			return Content{}, ErrEmpty
		}
	}
	data, err := desktopCommand(ctx, false, mime).Output()
	if err != nil {
		return Content{}, err
	}
	if len(data) == 0 {
		return Content{}, ErrEmpty
	}
	switch strings.ToLower(mime) {
	case "image/png":
		return Content{Kind: Image, PNG: data}, nil
	case "text/uri-list":
		return parseFiles(string(data))
	}
	return Content{Kind: Text, Text: string(data)}, nil
}

func parseFiles(data string) (Content, error) {
	c := Content{Kind: Files}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "file" || u.User != nil || (u.Host != "" && u.Host != "localhost") || !strings.HasPrefix(u.Path, "/") || strings.ContainsRune(u.Path, 0) {
			return Content{}, errors.New("expected local clipboard file URI")
		}
		c.Files = append(c.Files, u.Path)
	}
	if len(c.Files) == 0 {
		return Content{}, ErrEmpty
	}
	return c, nil
}

func writeDesktop(ctx context.Context, c Content) error {
	mime, data := "text/plain;charset=utf-8", []byte(c.Text)
	switch {
	case len(c.PNG) > 0:
		mime, data = "image/png", c.PNG
	case len(c.Files) > 0:
		mime = "text/uri-list"
		var paths strings.Builder
		for _, p := range c.Files {
			if !strings.HasPrefix(p, "/") {
				return errors.New("clipboard file must have an absolute path")
			}
			paths.WriteString((&url.URL{Scheme: "file", Path: p}).String() + "\r\n")
		}
		data = []byte(paths.String())
	case c.Kind != Text && len(data) == 0:
		return ErrEmpty
	}
	if runtime.GOOS == "darwin" && mime != "text/plain;charset=utf-8" {
		return errors.New("macOS clipboard supports text only")
	}
	cmd := desktopCommand(ctx, true, mime)
	cmd.Stdin = bytes.NewReader(data)
	return cmd.Run()
}
