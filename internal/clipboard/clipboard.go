// Package clipboard reads an image from the system clipboard. Terminals can
// only paste text, so an image has to be fetched with the platform's own
// tools; nothing here needs CGO.
package clipboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrNoImage means the clipboard holds no image.
var ErrNoImage = errors.New("no image on the clipboard")

// ErrUnsupported means this platform has no way to read a clipboard image.
var ErrUnsupported = errors.New("reading an image from the clipboard is not supported here")

const timeout = 10 * time.Second

// runner runs a command and returns its output. Tests replace it.
type runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%s: %s", name, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// ReadImage returns the clipboard's image bytes (PNG, JPEG or TIFF).
func ReadImage(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return readImage(ctx, runtime.GOOS, run)
}

func readImage(ctx context.Context, goos string, run runner) ([]byte, error) {
	switch goos {
	case "darwin":
		return readDarwin(ctx, run)
	case "linux":
		return readLinux(ctx, run)
	}
	return nil, ErrUnsupported
}

// macOS: `clipboard info` lists the types on the pasteboard; AppleScript can
// write one of them to a file.
var darwinClasses = []struct{ marker, class string }{
	{"PNGf", "PNGf"},
	{"JPEG", "JPEG"},
	{"TIFF", "TIFF"},
}

func readDarwin(ctx context.Context, run runner) ([]byte, error) {
	info, err := run(ctx, "osascript", "-e", "clipboard info")
	if err != nil {
		return nil, err
	}
	class := ""
	for _, c := range darwinClasses {
		if strings.Contains(string(info), c.marker) {
			class = c.class
			break
		}
	}
	if class == "" {
		return nil, ErrNoImage
	}
	dir, err := os.MkdirTemp("", "yolo-clip-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "clip")
	script := []string{
		"-e", fmt.Sprintf(`set theFile to POSIX file %q`, path),
		"-e", fmt.Sprintf("set theData to (the clipboard as «class %s»)", class),
		"-e", "set fh to open for access theFile with write permission",
		"-e", "set eof fh to 0",
		"-e", "write theData to fh",
		"-e", "close access fh",
	}
	if _, err := run(ctx, "osascript", script...); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, ErrNoImage
	}
	return data, nil
}

// Linux: wl-paste on Wayland, xclip on X11.
func readLinux(ctx context.Context, run runner) ([]byte, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if data, err := readWayland(ctx, run); err == nil || errors.Is(err, ErrNoImage) {
			return data, err
		}
	}
	data, err := readX11(ctx, run)
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("install wl-clipboard (Wayland) or xclip (X11) to paste images")
	}
	return data, err
}

func readWayland(ctx context.Context, run runner) ([]byte, error) {
	types, err := run(ctx, "wl-paste", "--list-types")
	if err != nil {
		return nil, err
	}
	mime := pickImageType(string(types))
	if mime == "" {
		return nil, ErrNoImage
	}
	return run(ctx, "wl-paste", "--type", mime)
}

func readX11(ctx context.Context, run runner) ([]byte, error) {
	targets, err := run(ctx, "xclip", "-selection", "clipboard", "-t", "TARGETS", "-o")
	if err != nil {
		return nil, err
	}
	mime := pickImageType(string(targets))
	if mime == "" {
		return nil, ErrNoImage
	}
	return run(ctx, "xclip", "-selection", "clipboard", "-t", mime, "-o")
}

// pickImageType prefers PNG, then JPEG, then any other image type listed.
func pickImageType(list string) string {
	var first string
	for _, line := range strings.Fields(list) {
		switch {
		case line == "image/png":
			return line
		case strings.HasPrefix(line, "image/") && first == "":
			first = line
		}
	}
	for _, line := range strings.Fields(list) {
		if line == "image/jpeg" {
			return line
		}
	}
	return first
}

// WriteText puts text on the system clipboard using the platform's own tool.
// It returns an error when no tool is available; callers may still have sent
// the text to the terminal, which can set the clipboard itself.
func WriteText(ctx context.Context, text string) error {
	return writeText(ctx, runtime.GOOS, text)
}

func writeText(ctx context.Context, goos, text string) error {
	var cmds [][]string
	switch goos {
	case "darwin":
		cmds = [][]string{{"pbcopy"}}
	default:
		cmds = [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	}
	for _, c := range cmds {
		path, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		cmd := exec.CommandContext(ctx, path, c[1:]...)
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	return ErrUnsupported
}
