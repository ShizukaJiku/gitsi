//go:build darwin

package clipboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const inspectPasteboard = `on run argv
  try
    if (clipboard info for «class furl») is not {} then
      set fileItems to the clipboard as «class furl»
      set output to "files" & linefeed
      if class of fileItems is list then
        repeat with fileItem in fileItems
          set output to output & POSIX path of (contents of fileItem) & linefeed
        end repeat
      else
        set output to output & POSIX path of fileItems & linefeed
      end if
      return output
    end if
  end try
  try
    if (clipboard info for «class PNGf») is not {} then
      set pngData to the clipboard as «class PNGf»
      set outputFile to open for access (POSIX file (item 1 of argv)) with write permission
      try
        set eof outputFile to 0
        write pngData to outputFile starting at eof
        close access outputFile
      on error errorMessage number errorNumber
        try
          close access outputFile
        end try
        error errorMessage number errorNumber
      end try
      return "image"
    end if
  end try
  return "text"
end run`

const writePasteboardImage = `on run argv
  set the clipboard to (read (POSIX file (item 1 of argv)) as «class PNGf»)
end run`

const writePasteboardFiles = `ObjC.import('AppKit');
ObjC.import('Foundation');
function run(argv) {
  const pasteboard = $.NSPasteboard.generalPasteboard;
  const filePaths = $.NSMutableArray.alloc.init;
  argv.forEach(function (path) {
    filePaths.addObject($(path));
  });
  pasteboard.clearContents;
  if (!pasteboard.setPropertyList_forType(filePaths, 'NSFilenamesPboardType')) {
    throw new Error('macOS rejected the file list');
  }
  return 'files';
}`

const readPasteboardFiles = `ObjC.import('AppKit');
ObjC.import('Foundation');
function run() {
  const pasteboard = $.NSPasteboard.generalPasteboard;
  const filePaths = pasteboard.propertyListForType('NSFilenamesPboardType');
  const paths = ObjC.deepUnwrap(filePaths);
  if (!Array.isArray(paths) || paths.length === 0) return '';
  if (!paths.every(function (path) { return typeof path === 'string' && path.startsWith('/'); })) return '';
  return paths.join('\n') + '\n';
}`

func runAppleScript(ctx context.Context, script string, args ...string) ([]byte, error) {
	commandArgs := append([]string{"-e", script}, args...)
	cmd := exec.CommandContext(ctx, "osascript", commandArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return nil, fmt.Errorf("osascript: %s: %w", detail, err)
		}
		return nil, fmt.Errorf("osascript: %w", err)
	}
	return out, nil
}

func runJavaScript(ctx context.Context, script string, args ...string) ([]byte, error) {
	commandArgs := append([]string{"-l", "JavaScript", "-e", script}, args...)
	cmd := exec.CommandContext(ctx, "osascript", commandArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return nil, fmt.Errorf("osascript: %s: %w", detail, err)
		}
		return nil, fmt.Errorf("osascript: %w", err)
	}
	return out, nil
}

func readSystemClipboard(ctx context.Context) (Content, error) {
	fileList, err := runJavaScript(ctx, readPasteboardFiles)
	if err != nil {
		return Content{}, err
	}
	if strings.TrimSpace(string(fileList)) != "" {
		return parsePasteboardFiles(string(fileList))
	}

	imageFile, err := os.CreateTemp("", "gitsi-clipboard-*.png")
	if err != nil {
		return Content{}, fmt.Errorf("create temporary clipboard image: %w", err)
	}
	imagePath := imageFile.Name()
	if err := imageFile.Close(); err != nil {
		os.Remove(imagePath)
		return Content{}, err
	}
	defer os.Remove(imagePath)

	out, err := runAppleScript(ctx, inspectPasteboard, imagePath)
	if err != nil {
		return Content{}, err
	}
	result := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
	switch {
	case result == "image":
		data, err := os.ReadFile(imagePath)
		if err != nil {
			return Content{}, fmt.Errorf("read clipboard image: %w", err)
		}
		if len(data) == 0 {
			return Content{}, ErrEmpty
		}
		return Content{Kind: Image, PNG: data}, nil
	case result == "text":
		cmd := exec.CommandContext(ctx, "pbpaste")
		data, err := cmd.Output()
		if err != nil {
			return Content{}, fmt.Errorf("read clipboard text: %w", err)
		}
		if len(data) == 0 {
			return Content{}, ErrEmpty
		}
		return Content{Kind: Text, Text: string(data)}, nil
	case strings.HasPrefix(result, "files\n"):
		return parsePasteboardFiles(strings.TrimPrefix(result, "files\n"))
	default:
		return Content{}, fmt.Errorf("unexpected AppleScript clipboard response: %.80q", result)
	}
}

func parsePasteboardFiles(output string) (Content, error) {
	files := make([]string, 0)
	for _, path := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		path = strings.TrimSuffix(path, "\r")
		if path == "" || !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
			return Content{}, fmt.Errorf("expected absolute local paths in the macOS clipboard file list, got %q", path)
		}
		files = append(files, path)
	}
	if len(files) == 0 {
		return Content{}, ErrEmpty
	}
	return Content{Kind: Files, Files: files}, nil
}

func writeSystemClipboard(ctx context.Context, c Content) error {
	switch {
	case len(c.PNG) > 0:
		imageFile, err := os.CreateTemp("", "gitsi-clipboard-*.png")
		if err != nil {
			return fmt.Errorf("create temporary clipboard image: %w", err)
		}
		imagePath := imageFile.Name()
		defer os.Remove(imagePath)
		if _, err := imageFile.Write(c.PNG); err != nil {
			imageFile.Close()
			return fmt.Errorf("write temporary clipboard image: %w", err)
		}
		if err := imageFile.Close(); err != nil {
			return err
		}
		_, err = runAppleScript(ctx, writePasteboardImage, imagePath)
		return err
	case len(c.Files) > 0:
		for _, path := range c.Files {
			if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
				return errors.New("clipboard file paths must be absolute and cannot contain line breaks")
			}
		}
		_, err := runJavaScript(ctx, writePasteboardFiles, c.Files...)
		return err
	case c.Kind == Text || c.Text != "":
		cmd := exec.CommandContext(ctx, "pbcopy")
		cmd.Stdin = strings.NewReader(c.Text)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("write clipboard text: %s: %w", strings.TrimSpace(string(out)), err)
		}
		return nil
	default:
		return ErrEmpty
	}
}
