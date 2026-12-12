// Package imageprep checks and shrinks images before they go to a model.
package imageprep

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
	_ "image/gif"
)

const (
	// MaxRawBytes is the largest input accepted at all.
	MaxRawBytes = 25 << 20
	// MaxSendBytes keeps a single image under the smallest common provider
	// limit (Anthropic allows 5 MB).
	MaxSendBytes = 4_500_000
	// MaxEdge is the longest side sent. Providers shrink larger images
	// themselves, so sending more only costs upload time.
	MaxEdge = 1568
)

// Image is ready to attach to a message.
type Image struct {
	Name      string
	MediaType string
	Data      []byte
}

// sendable media types, as the providers accept them.
var sendable = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// Prepare validates data as an image and returns it in a form providers take.
// A valid image that is small enough is returned untouched; a large one is
// scaled down; formats providers do not take (TIFF, BMP) are converted.
func Prepare(data []byte, name string) (Image, error) {
	if len(data) == 0 {
		return Image{}, errors.New("the image is empty")
	}
	if len(data) > MaxRawBytes {
		return Image{}, fmt.Errorf("the image is %d MB; the limit is %d MB", len(data)>>20, MaxRawBytes>>20)
	}
	mediaType := detect(data)
	if mediaType == "" {
		return Image{}, errors.New("not a supported image (png, jpeg, gif, webp, tiff and bmp work)")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("cannot read the image: %w", err)
	}
	if sendable[mediaType] && len(data) <= MaxSendBytes && max(cfg.Width, cfg.Height) <= MaxEdge {
		return Image{Name: displayName(name, mediaType), MediaType: mediaType, Data: data}, nil
	}

	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("cannot read the image: %w", err)
	}
	out, outType, err := shrink(src, mediaType == "image/png" || mediaType == "image/gif" || mediaType == "image/webp" || !sendable[mediaType])
	if err != nil {
		return Image{}, err
	}
	return Image{Name: displayName(name, outType), MediaType: outType, Data: out}, nil
}

// detect names the media type from the bytes, or "" if it is not an image we read.
func detect(data []byte) string {
	if bytes.HasPrefix(data, []byte("II*\x00")) || bytes.HasPrefix(data, []byte("MM\x00*")) {
		return "image/tiff"
	}
	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
		return t
	}
	return ""
}

// shrink scales src to fit MaxEdge and encodes it under MaxSendBytes. Lossless
// sources stay PNG when that fits, everything else becomes JPEG.
func shrink(src image.Image, preferPNG bool) ([]byte, string, error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if edge := max(w, h); edge > MaxEdge {
		w, h = max(w*MaxEdge/edge, 1), max(h*MaxEdge/edge, 1)
	}
	for attempt := 0; attempt < 4; attempt++ {
		scaled := resize(src, w, h)
		if preferPNG {
			var buf bytes.Buffer
			if err := png.Encode(&buf, scaled); err == nil && buf.Len() <= MaxSendBytes {
				return buf.Bytes(), "image/png", nil
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, flatten(scaled), &jpeg.Options{Quality: 85 - attempt*5}); err != nil {
			return nil, "", err
		}
		if buf.Len() <= MaxSendBytes {
			return buf.Bytes(), "image/jpeg", nil
		}
		w, h = max(w*3/4, 1), max(h*3/4, 1) // still too big: try smaller
	}
	return nil, "", errors.New("could not make the image small enough to send")
}

func resize(src image.Image, w, h int) image.Image {
	if b := src.Bounds(); b.Dx() == w && b.Dy() == h {
		return src
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return dst
}

// flatten puts transparent images on white, since JPEG has no alpha.
func flatten(src image.Image) image.Image {
	b := src.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, image.White, image.Point{}, draw.Src)
	draw.Draw(dst, b, src, b.Min, draw.Over)
	return dst
}

func displayName(name, mediaType string) string {
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[mediaType]
	base := strings.TrimSpace(filepath.Base(name))
	if base == "" || base == "." {
		return "image" + ext
	}
	if ext != "" && !strings.EqualFold(filepath.Ext(base), ext) && !(ext == ".jpg" && strings.EqualFold(filepath.Ext(base), ".jpeg")) {
		base = strings.TrimSuffix(base, filepath.Ext(base)) + ext
	}
	return base
}

// ExtensionFor returns the file extension for a media type, without the dot.
func ExtensionFor(mediaType string) string {
	switch mediaType {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	}
	return "bin"
}
