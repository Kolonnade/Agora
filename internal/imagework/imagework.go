// Package imagework decodes uploaded images without letting them use up the
// server's memory. A file of a few KB can decode to gigabytes, and several
// ordinary photos at once add up, so every decode in Agora goes through
// Process: one at a time, each within MaxMemory.
package imagework

import (
	"io"

	"github.com/Kolonnade/Poikile/process/image"
)

// MaxMemory is what one image may need while it is processed. A
// 48-megapixel phone photo fits; the systemd unit allows the server 700 MB.
const MaxMemory = 256 << 20

var slot = make(chan struct{}, 1)

// Variants are the renditions Agora keeps of an uploaded image. It stores
// the uploaded file itself, so it asks for no full-size rendition, which
// would need several times the memory.
func Variants() image.Config {
	c := image.DefaultConfig()
	var vs []image.Variant
	for _, v := range c.Variants {
		if v.Served {
			vs = append(vs, v)
		}
	}
	c.Variants = vs
	return c
}

// Process is image.Process within MaxMemory, one image at a time.
func Process(r io.Reader, cfg image.Config) (image.Result, error) {
	if cfg.MaxMemory == 0 || cfg.MaxMemory > MaxMemory {
		cfg.MaxMemory = MaxMemory
	}
	slot <- struct{}{}
	defer func() { <-slot }()
	return image.Process(r, cfg)
}
