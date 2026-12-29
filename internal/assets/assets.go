// Package assets stores room files through Poikile: one bucket per room, any
// file type, images also re-encoded into display variants. Artifacts (0075)
// have a bucket each too, holding their files as uploaded.
//
// Object keys are "<uuid>/original" for the uploaded bytes and
// "<uuid>/<variant>" for image variants, so every key of an asset shares one
// prefix (and a filesystem store never needs a file and a directory with the
// same name). Filenames never reach storage
// (Poikile rule 5); they live in Postgres.
package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/process/image"
	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/imagework"
	"github.com/Kolonnade/Agora/internal/store"
)

// BucketKind is the Poikile bucket kind for rooms.
const BucketKind = "rm"

// Errors callers map to client errors.
var (
	ErrTooLarge     = errors.New("assets: file is larger than allowed")
	ErrSizeMismatch = errors.New("assets: uploaded size does not match the declared size")
	ErrRefused      = errors.New("assets: refused by the caller")
	ErrNotImage     = errors.New("assets: declared as an image, but the bytes are not one")
	ErrBadType      = errors.New("assets: content_type must be a MIME type such as text/markdown")
)

// BucketDeleter is the Poikile Provider method that removes an empty bucket.
type BucketDeleter interface {
	DeleteBucket(ctx context.Context, name string) error
}

// Service is the room file store.
type Service struct {
	Provider pstore.Provider
	Template bucket.Template
	Prefix   string // bucket name prefix, e.g. "agora-"
	Images   image.Config
	TempDir  string
	// OnDelete runs before an object is deleted, to evict it from any cache
	// (Poikile rule 9).
	OnDelete func(bucket, key string)
}

// OriginalKey is the object key of an asset's uploaded bytes.
func OriginalKey(id string) string { return id + "/original" }

// BucketName names the bucket for a room.
func (s *Service) BucketName(roomID string) (string, error) {
	return bucket.Name(s.Prefix, BucketKind, roomID)
}

// ExportsKind is the Poikile bucket kind of a room's exports bucket, which
// holds its zip archives (0033). It is not the room's own bucket, so a room
// deletion that completes leaves archives until they expire.
const ExportsKind = "ex"

// ExportsBucket names a room's exports bucket.
func (s *Service) ExportsBucket(roomID string) (string, error) {
	return bucket.Name(s.Prefix, ExportsKind, roomID)
}

// ArtifactsKind is the Poikile bucket kind of an artifact's bucket (0075):
// each artifact has its own, as each room does.
const ArtifactsKind = "ar"

// ArtifactBucket names an artifact's bucket.
func (s *Service) ArtifactBucket(artifactID string) (string, error) {
	return bucket.Name(s.Prefix, ArtifactsKind, artifactID)
}

// ArtifactObjectKey is the key of one stored artifact file, "v<n>/<uuid>"
// for the version n that stored it. The file's path in the artifact lives
// in Postgres only (Poikile rule 5).
func ArtifactObjectKey(version int, fileID string) string {
	return "v" + strconv.Itoa(version) + "/" + fileID
}

// PutObject stores bytes under key, as the given type.
func (s *Service) PutObject(ctx context.Context, bkt, key, contentType string, data []byte) error {
	return s.Provider.Put(ctx, bkt, key, bytes.NewReader(data), pstore.ObjectInfo{ContentType: contentType, Size: int64(len(data))})
}

// OpenObject reads one object.
func (s *Service) OpenObject(ctx context.Context, bkt, key string) (io.ReadCloser, pstore.ObjectInfo, error) {
	return s.Provider.Get(ctx, bkt, key)
}

// DeleteObject removes one object, evicting it from caches first. A
// missing object is not an error.
func (s *Service) DeleteObject(ctx context.Context, bkt, key string) error {
	if s.OnDelete != nil {
		s.OnDelete(bkt, key)
	}
	if err := s.Provider.Delete(ctx, bkt, key); err != nil && !errors.Is(err, pstore.ErrNotFound) {
		return err
	}
	return nil
}

// EnsureBucket creates a room's bucket with Poikile's baseline.
func (s *Service) EnsureBucket(ctx context.Context, name string) error {
	return s.Provider.EnsureBucket(ctx, name, s.Template)
}

// NormalizeType checks a declared content type and returns it lowercased,
// with parameters kept (e.g. "text/plain; charset=utf-8").
func NormalizeType(ct string) (string, error) {
	mt, params, err := mime.ParseMediaType(strings.TrimSpace(ct))
	if err != nil || !strings.Contains(mt, "/") || strings.HasPrefix(mt, "/") || strings.HasSuffix(mt, "/") {
		return "", ErrBadType
	}
	return mime.FormatMediaType(mt, params), nil
}

// BaseType is the media type without parameters.
func BaseType(ct string) string {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.ToLower(ct)
	}
	return mt
}

// processable are the declared types Poikile re-encodes into variants.
var processable = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
	"image/heic": true, "image/heif": true,
}

// IsProcessable reports whether a declared type is a raster image Agora
// makes display variants for.
func IsProcessable(ct string) bool { return processable[BaseType(ct)] }

// Store writes an upload to the room's bucket: it spools body to a temporary
// file (bounded by declared size), hashes and sniffs it, stores the bytes as
// uploaded under the asset id, and for raster images writes the re-encoded
// variants too. When all of body is there, and before anything is stored, it
// asks begin, and stops with ErrRefused if that says no.
func (s *Service) Store(ctx context.Context, bkt string, a store.Asset, body io.Reader, begin func() bool) (store.Ready, error) {
	f, err := os.CreateTemp(s.TempDir, "agora-upload-*")
	if err != nil {
		return store.Ready{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, a.Size+1))
	if err != nil {
		return store.Ready{}, err
	}
	if n != a.Size {
		return store.Ready{}, ErrSizeMismatch
	}
	head := make([]byte, 512)
	hn, _ := f.ReadAt(head, 0)
	sniffed := http.DetectContentType(head[:hn])
	r := store.Ready{Size: n, SHA256: hex.EncodeToString(h.Sum(nil)), SniffedType: BaseType(sniffed), Kind: "file"}

	declared := BaseType(a.ContentType)
	if IsProcessable(declared) {
		if !strings.HasPrefix(r.SniffedType, "image/") && !isHEIF(head[:hn]) {
			return store.Ready{}, ErrNotImage
		}
		if isHEIF(head[:hn]) {
			r.SniffedType = declared
		}
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return store.Ready{}, err
	}
	if !begin() {
		return store.Ready{}, ErrRefused
	}
	if err := s.Provider.Put(ctx, bkt, OriginalKey(a.ID), f, pstore.ObjectInfo{ContentType: a.ContentType, Size: n}); err != nil {
		return store.Ready{}, fmt.Errorf("assets: put: %w", err)
	}

	if IsProcessable(declared) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return r, err
		}
		res, err := imagework.Process(f, s.Images)
		if err != nil {
			// Undecodable image: keep it as a plain file rather than refuse
			// the upload. It is still never served inline.
			r.SniffedType = "application/octet-stream"
			return r, nil
		}
		r.Kind = "image"
		r.Width, r.Height = res.Width, res.Height
		for _, v := range res.Variants {
			if !v.Served {
				continue
			}
			key := a.ID + "/" + v.Name
			if err := s.Provider.Put(ctx, bkt, key, bytes.NewReader(v.Data), pstore.ObjectInfo{ContentType: v.ContentType, Size: int64(len(v.Data))}); err != nil {
				return r, fmt.Errorf("assets: put variant: %w", err)
			}
			r.Variants = append(r.Variants, store.Variant{Name: v.Name, Width: v.Width, Height: v.Height, ContentType: v.ContentType, Size: int64(len(v.Data))})
		}
	}
	return r, nil
}

func isHEIF(b []byte) bool {
	if len(b) < 12 || string(b[4:8]) != "ftyp" {
		return false
	}
	switch string(b[8:12]) {
	case "heic", "heix", "hevc", "hevx", "mif1", "msf1", "heim", "heis", "avic":
		return true
	}
	return false
}

// Open returns the uploaded bytes (variant "") or one variant.
func (s *Service) Open(ctx context.Context, bkt string, a store.Asset, variant string) (io.ReadCloser, pstore.ObjectInfo, error) {
	key := OriginalKey(a.ID)
	if variant != "" {
		key = a.ID + "/" + variant
	}
	return s.Provider.Get(ctx, bkt, key)
}

// Delete removes an asset's objects, evicting each from caches first.
func (s *Service) Delete(ctx context.Context, bkt string, a store.Asset) error {
	// The bare id is the key layout before "<id>/original"; deleting it too
	// costs nothing and keeps early development data deletable.
	keys := []string{OriginalKey(a.ID), a.ID}
	for _, v := range a.Variants {
		keys = append(keys, a.ID+"/"+v.Name)
	}
	var first error
	for _, k := range keys {
		if s.OnDelete != nil {
			s.OnDelete(bkt, k)
		}
		if err := s.Provider.Delete(ctx, bkt, k); err != nil && !errors.Is(err, pstore.ErrNotFound) && first == nil {
			first = err
		}
	}
	return first
}

// DeleteBucket removes a room's (already emptied) bucket.
func (s *Service) DeleteBucket(ctx context.Context, bkt string) error {
	d, ok := s.Provider.(BucketDeleter)
	if !ok {
		return errors.New("assets: storage provider cannot delete buckets")
	}
	return d.DeleteBucket(ctx, bkt)
}
