// Package avatar turns an uploaded picture into a member's avatar: a square
// PNG, center-cropped and scaled to Size pixels.
package avatar

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"

	"github.com/Kolonnade/Agora/internal/imagework"
	pimage "github.com/Kolonnade/Poikile/process/image"
	"golang.org/x/image/draw"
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
	// Poikile decodes, applies the EXIF orientation (phone photos are often
	// stored sideways with a rotate tag), and flattens; it re-encodes at a
	// size comfortably above ours, which we then crop and scale.
	res, err := imagework.Process(bytes.NewReader(b), pimage.Config{
		Variants: []pimage.Variant{{Name: "avatar", LongEdge: 4 * Size, Quality: 95, Served: true}},
		MaxBytes: MaxBytes, MaxPixels: maxPixels,
	})
	if errors.Is(err, pimage.ErrTooLarge) || errors.Is(err, pimage.ErrTooManyPixels) {
		return nil, errors.New("avatar: image is too large")
	}
	if err != nil || len(res.Variants) == 0 {
		return nil, ErrNotImage
	}
	src, err := jpeg.Decode(bytes.NewReader(res.Variants[0].Data))
	if err != nil {
		return nil, ErrNotImage
	}
	r := src.Bounds()
	side := min(r.Dx(), r.Dy())
	// The center square. (image.Rect would reorder a half-built rectangle,
	// so build it from its corner.)
	corner := image.Pt(r.Min.X+(r.Dx()-side)/2, r.Min.Y+(r.Dy()-side)/2)
	crop := image.Rectangle{Min: corner, Max: corner.Add(image.Pt(side, side))}
	n := min(Size, side)
	dst := image.NewNRGBA(image.Rect(0, 0, n, n))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
