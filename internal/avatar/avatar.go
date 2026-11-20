// Package avatar turns an uploaded picture into a member's avatar: a square
// PNG, center-cropped and scaled to Size pixels.
package avatar

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"  // decoder
	_ "image/jpeg" // decoder
	"image/png"
	"net/http"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decoder
)

// Size is the edge of a stored avatar in pixels.
const Size = 256

// MaxBytes bounds an uploaded picture.
const MaxBytes = 8 << 20

// maxPixels bounds a decoded picture, so a small file cannot expand into a
// huge bitmap.
const maxPixels = 64 << 20

// ErrNotImage is returned for anything that is not a PNG, JPEG, GIF or WebP.
var ErrNotImage = errors.New("avatar: not a PNG, JPEG, GIF or WebP image")

// Types are the accepted content types.
var Types = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Make decodes b and returns the avatar PNG.
func Make(b []byte) ([]byte, error) {
	switch http.DetectContentType(b) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return nil, ErrNotImage
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, ErrNotImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errors.New("avatar: image is too large")
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, ErrNotImage
	}
	r := src.Bounds()
	side := min(r.Dx(), r.Dy())
	crop := image.Rect(r.Min.X+(r.Dx()-side)/2, r.Min.Y+(r.Dy()-side)/2, 0, 0)
	crop.Max = crop.Min.Add(image.Pt(side, side))
	n := min(Size, side)
	dst := image.NewNRGBA(image.Rect(0, 0, n, n))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
