package clipboard

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

var scriptPath = regexp.MustCompile(`POSIX file "([^"]+)"`)

// fakeRun answers commands from a table keyed by the joined command line, and
// plays the part of osascript writing a file.
type fakeRun struct {
	answers map[string]string
	errs    map[string]error
	imgData []byte
	calls   []string
}

func (f *fakeRun) run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	for prefix, err := range f.errs {
		if strings.HasPrefix(line, prefix) {
			return nil, err
		}
	}
	if m := scriptPath.FindStringSubmatch(line); m != nil && name == "osascript" {
		if err := os.WriteFile(m[1], f.imgData, 0o600); err != nil {
			return nil, err
		}
		return nil, nil
	}
	for prefix, out := range f.answers {
		if strings.HasPrefix(line, prefix) {
			if strings.HasSuffix(prefix, "-o") || strings.Contains(line, "--type") {
				return []byte(out), nil
			}
			return []byte(out), nil
		}
	}
	return nil, errors.New("unexpected command: " + line)
}

func TestDarwinReadsPNGFirst(t *testing.T) {
	f := &fakeRun{
		answers: map[string]string{"osascript -e clipboard info": `«class PNGf», 4096, TIFF picture, 8192, «class utf8», 5`},
		imgData: []byte("PNG-BYTES"),
	}
	data, err := readImage(context.Background(), "darwin", f.run)
	if err != nil || string(data) != "PNG-BYTES" {
		t.Fatalf("got %q %v", data, err)
	}
	if last := f.calls[len(f.calls)-1]; !strings.Contains(last, "«class PNGf»") {
		t.Fatalf("should have asked for PNG: %s", last)
	}
}

func TestDarwinFallsBackToJPEGThenTIFF(t *testing.T) {
	for info, class := range map[string]string{
		"«class JPEG», 100, TIFF picture, 200": "JPEG",
		"TIFF picture, 200":                    "TIFF",
	} {
		f := &fakeRun{answers: map[string]string{"osascript -e clipboard info": info}, imgData: []byte("X")}
		if _, err := readImage(context.Background(), "darwin", f.run); err != nil {
			t.Fatalf("%s: %v", info, err)
		}
		if last := f.calls[len(f.calls)-1]; !strings.Contains(last, "«class "+class+"»") {
			t.Errorf("%s: asked for %s", info, last)
		}
	}
}

func TestDarwinNoImageAndErrors(t *testing.T) {
	f := &fakeRun{answers: map[string]string{"osascript -e clipboard info": "«class utf8», 12"}}
	if _, err := readImage(context.Background(), "darwin", f.run); !errors.Is(err, ErrNoImage) {
		t.Fatalf("err = %v", err)
	}
	f = &fakeRun{errs: map[string]error{"osascript -e clipboard info": errors.New("boom")}}
	if _, err := readImage(context.Background(), "darwin", f.run); err == nil || errors.Is(err, ErrNoImage) {
		t.Fatalf("err = %v", err)
	}
	f = &fakeRun{answers: map[string]string{"osascript -e clipboard info": "«class PNGf», 1"}, imgData: nil}
	if _, err := readImage(context.Background(), "darwin", f.run); !errors.Is(err, ErrNoImage) {
		t.Fatalf("an empty file means no image, got %v", err)
	}
}

func TestLinuxX11(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	f := &fakeRun{answers: map[string]string{
		"xclip -selection clipboard -t TARGETS -o":   "TARGETS\ntext/plain\nimage/png\n",
		"xclip -selection clipboard -t image/png -o": "PNGDATA",
	}}
	data, err := readImage(context.Background(), "linux", f.run)
	if err != nil || string(data) != "PNGDATA" {
		t.Fatalf("got %q %v", data, err)
	}

	f = &fakeRun{answers: map[string]string{"xclip -selection clipboard -t TARGETS -o": "TARGETS\ntext/plain\n"}}
	if _, err := readImage(context.Background(), "linux", f.run); !errors.Is(err, ErrNoImage) {
		t.Fatalf("err = %v", err)
	}

	f = &fakeRun{errs: map[string]error{"xclip": exec.ErrNotFound}}
	if _, err := readImage(context.Background(), "linux", f.run); err == nil || !strings.Contains(err.Error(), "install wl-clipboard") {
		t.Fatalf("a missing tool needs a helpful message, got %v", err)
	}
}

func TestLinuxWayland(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	f := &fakeRun{answers: map[string]string{
		"wl-paste --list-types":      "text/plain\nimage/jpeg\n",
		"wl-paste --type image/jpeg": "JPEGDATA",
	}}
	data, err := readImage(context.Background(), "linux", f.run)
	if err != nil || string(data) != "JPEGDATA" {
		t.Fatalf("got %q %v", data, err)
	}
	f = &fakeRun{answers: map[string]string{"wl-paste --list-types": "text/plain\n"}}
	if _, err := readImage(context.Background(), "linux", f.run); !errors.Is(err, ErrNoImage) {
		t.Fatalf("err = %v", err)
	}
}

func TestOtherPlatformsAreUnsupported(t *testing.T) {
	if _, err := readImage(context.Background(), "windows", nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestPickImageType(t *testing.T) {
	for in, want := range map[string]string{
		"text/plain image/webp image/png": "image/png",
		"image/webp image/jpeg":           "image/jpeg",
		"image/webp text/plain":           "image/webp",
		"text/plain":                      "",
	} {
		if got := pickImageType(in); got != want {
			t.Errorf("pickImageType(%q) = %q, want %q", in, got, want)
		}
	}
}
