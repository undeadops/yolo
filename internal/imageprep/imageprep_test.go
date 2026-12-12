package imageprep

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

// noisy builds an image that does not compress, so sizes are predictable.
func noisy(w, h int, alpha bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256))
		img.Pix[i+3] = 255
		if alpha && (i/4)%2 == 0 {
			img.Pix[i+3] = 128
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func dims(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

func TestSmallImagesPassThroughUntouched(t *testing.T) {
	small := encodePNG(t, noisy(40, 30, false))
	got, err := Prepare(small, "shot.png")
	if err != nil || !bytes.Equal(got.Data, small) || got.MediaType != "image/png" || got.Name != "shot.png" {
		t.Fatalf("png: %+v %v", got, err)
	}

	var jb bytes.Buffer
	jpeg.Encode(&jb, noisy(50, 50, false), nil)
	got, err = Prepare(jb.Bytes(), "photo.jpeg")
	if err != nil || got.MediaType != "image/jpeg" || got.Name != "photo.jpeg" || !bytes.Equal(got.Data, jb.Bytes()) {
		t.Fatalf("jpeg: %+v %v", got.MediaType, err)
	}

	var gb bytes.Buffer
	pal := image.NewPaletted(image.Rect(0, 0, 8, 8), []color.Color{color.Black, color.White})
	gif.Encode(&gb, pal, nil)
	if got, err = Prepare(gb.Bytes(), ""); err != nil || got.MediaType != "image/gif" || got.Name != "image.gif" {
		t.Fatalf("gif: %+v %v", got, err)
	}
}

func TestLargeDimensionsAreScaledToFit(t *testing.T) {
	big := encodePNG(t, noisy(3000, 2000, false)) // roughly 18 MB of noise
	got, err := Prepare(big, "wide.png")
	if err != nil {
		t.Fatal(err)
	}
	w, h := dims(t, got.Data)
	if max(w, h) != MaxEdge || w != 1568 || h < 1040 || h > 1048 {
		t.Fatalf("scaled to %dx%d, want 1568 wide with the aspect kept", w, h)
	}
	if len(got.Data) > MaxSendBytes {
		t.Fatalf("%d bytes is over the limit", len(got.Data))
	}
}

func TestOversizedBytesFallBackToJPEG(t *testing.T) {
	data := encodePNG(t, noisy(1500, 1500, false)) // within the edge limit, about 6.7 MB as PNG
	if len(data) <= MaxSendBytes {
		t.Skipf("fixture is only %d bytes", len(data))
	}
	got, err := Prepare(data, "dense.png")
	if err != nil {
		t.Fatal(err)
	}
	if got.MediaType != "image/jpeg" || len(got.Data) > MaxSendBytes || got.Name != "dense.jpg" {
		t.Fatalf("got %s %d bytes name %s", got.MediaType, len(got.Data), got.Name)
	}
}

func TestTransparentPNGStaysPNGWhenItFits(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2000, 100)) // wide but light: transparent
	got, err := Prepare(encodePNG(t, img), "logo.png")
	if err != nil || got.MediaType != "image/png" {
		t.Fatalf("got %s %v", got.MediaType, err)
	}
	if w, _ := dims(t, got.Data); w != MaxEdge {
		t.Fatalf("width = %d", w)
	}
}

func TestTIFFAndBMPAreConvertedToPNG(t *testing.T) {
	var tb bytes.Buffer
	if err := tiff.Encode(&tb, noisy(30, 20, false), nil); err != nil {
		t.Fatal(err)
	}
	got, err := Prepare(tb.Bytes(), "clip")
	if err != nil || got.MediaType != "image/png" || got.Name != "clip.png" {
		t.Fatalf("tiff: %+v %v", got.MediaType, err)
	}
	if w, h := dims(t, got.Data); w != 30 || h != 20 {
		t.Fatalf("converted size %dx%d", w, h)
	}

	var bb bytes.Buffer
	bmp.Encode(&bb, noisy(10, 10, false))
	if got, err := Prepare(bb.Bytes(), "x.bmp"); err != nil || got.MediaType != "image/png" || got.Name != "x.png" {
		t.Fatalf("bmp: %+v %v", got.MediaType, err)
	}
}

func TestWebPIsRecognized(t *testing.T) {
	// A 1x1 lossless WebP.
	data, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	got, err := Prepare(data, "w.webp")
	if err != nil || got.MediaType != "image/webp" || got.Name != "w.webp" {
		t.Fatalf("webp: %+v %v", got, err)
	}
}

func TestRejectsNonImagesAndExtremes(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":   {},
		"text":    []byte("hello, I am not a picture"),
		"corrupt": append([]byte("\x89PNG\r\n\x1a\n"), []byte("garbage")...),
		"huge":    bytes.Repeat([]byte{0}, MaxRawBytes+1),
	} {
		if _, err := Prepare(data, "x"); err == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
	if _, err := Prepare([]byte("<html>"), "x"); err == nil || !strings.Contains(err.Error(), "supported image") {
		t.Fatalf("err = %v", err)
	}
}

func TestDisplayName(t *testing.T) {
	for _, c := range []struct{ name, mt, want string }{
		{"", "image/png", "image.png"},
		{"shot", "image/png", "shot.png"},
		{"a.PNG", "image/png", "a.PNG"},
		{"p.jpeg", "image/jpeg", "p.jpeg"},
		{"p.png", "image/jpeg", "p.jpg"},
		{"/tmp/dir/Screen Shot.png", "image/png", "Screen Shot.png"},
	} {
		if got := displayName(c.name, c.mt); got != c.want {
			t.Errorf("displayName(%q,%q) = %q, want %q", c.name, c.mt, got, c.want)
		}
	}
	if ExtensionFor("image/jpeg") != "jpg" || ExtensionFor("image/x") != "bin" {
		t.Fatal("extensions")
	}
}
