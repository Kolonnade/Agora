package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Variant is a display size of an image.
type Variant struct {
	Name        string `json:"name"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// Asset is a stored file. Its id is also its object key (Poikile rule 5).
type Asset struct {
	ID          string    `json:"id"`
	RoomID      string    `json:"room_id"`
	UploaderID  string    `json:"uploader_id"`
	ViaKeyID    *string   `json:"-"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SniffedType string    `json:"sniffed_type"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	Kind        string    `json:"kind"`
	Status      string    `json:"status"`
	Variants    []Variant `json:"variants"`
	Width       *int      `json:"width,omitempty"`
	Height      *int      `json:"height,omitempty"`
	// Language is the language a voice clip was transcribed in, set when
	// its uploader transcribes it (0120); empty when never transcribed.
	Language  string    `json:"language,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

const assetCols = `s.id, s.room_id, s.uploader_id, s.via_key_id, s.filename, s.content_type, s.sniffed_type, s.size, s.sha256, s.kind, s.status, s.variants, s.width, s.height, s.language, s.created_at`

func scanAssetWith(row pgx.Row, extra ...any) (Asset, error) {
	var (
		a  Asset
		vb []byte
	)
	dst := append(extra, &a.ID, &a.RoomID, &a.UploaderID, &a.ViaKeyID, &a.Filename, &a.ContentType, &a.SniffedType, &a.Size, &a.SHA256, &a.Kind, &a.Status, &vb, &a.Width, &a.Height, &a.Language, &a.CreatedAt)
	if err := row.Scan(dst...); err != nil {
		return a, notFound(err)
	}
	_ = json.Unmarshal(vb, &a.Variants)
	if a.Variants == nil {
		a.Variants = []Variant{}
	}
	return a, nil
}

// CreateAsset records a pending upload.
func (s *Store) CreateAsset(ctx context.Context, roomID, uploaderID, keyID, filename, contentType string, size int64) (Asset, error) {
	return scanAssetWith(s.Pool.QueryRow(ctx, `INSERT INTO assets AS s (room_id, uploader_id, via_key_id, filename, content_type, size)
		VALUES ($1, $2, NULLIF($3,'')::uuid, $4, $5, $6) RETURNING `+assetCols, roomID, uploaderID, keyID, filename, contentType, size))
}

// Asset returns an asset in an active room.
func (s *Store) Asset(ctx context.Context, id string) (Asset, error) {
	return scanAssetWith(s.Pool.QueryRow(ctx, `SELECT `+assetCols+` FROM assets s JOIN rooms r ON r.id = s.room_id
		WHERE s.id = $1 AND r.status = 'active'`, id))
}

// SetAssetLanguage records the language a voice clip was transcribed in, if
// uploaderID uploaded it; anyone else's transcription leaves it alone. It
// reports whether the asset changed.
func (s *Store) SetAssetLanguage(ctx context.Context, assetID, uploaderID, lang string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE assets SET language = $3 WHERE id = $1 AND uploader_id = $2`, assetID, uploaderID, lang)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// Ready is what an upload turned out to be.
type Ready struct {
	Size        int64
	SniffedType string
	SHA256      string
	Kind        string
	Variants    []Variant
	Width       int
	Height      int
}

// ErrBudget means the room has no room left for this many bytes.
var ErrBudget = errBudget{}

type errBudget struct{}

func (errBudget) Error() string { return "store: room storage budget exceeded" }

// MarkAssetReady finishes an upload, charging its bytes to the room. The total
// bytes stored for the variants count too (Poikile rule 8).
func (s *Store) MarkAssetReady(ctx context.Context, id string, r Ready, roomBudget, daily int64) (Asset, error) {
	var a Asset
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var total int64 = r.Size
		for _, v := range r.Variants {
			total += v.Size
		}
		var roomID string
		if err := tx.QueryRow(ctx, `SELECT room_id FROM assets WHERE id = $1 AND status = 'pending'`, id).Scan(&roomID); err != nil {
			return notFound(err)
		}
		var used int64
		if err := tx.QueryRow(ctx, `UPDATE rooms SET bytes_used = bytes_used + $2 WHERE id = $1 AND status = 'active' RETURNING bytes_used`, roomID, total).Scan(&used); err != nil {
			return notFound(err)
		}
		if roomBudget > 0 && used > roomBudget {
			return ErrBudget
		}
		if daily > 0 {
			// Every upload counted, this one at its real size; pending ones at
			// their declared size, so parallel uploads cannot slip past.
			var recent int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM assets WHERE room_id = $1 AND id <> $2
				AND created_at > now() - interval '24 hours'`, roomID, id).Scan(&recent); err != nil {
				return err
			}
			if recent+r.Size > daily {
				return ErrDailyLimit
			}
		}
		vb, _ := json.Marshal(r.Variants)
		if r.Variants == nil {
			vb = []byte("[]")
		}
		var w, h any
		if r.Width > 0 {
			w, h = r.Width, r.Height
		}
		var err error
		a, err = scanAssetWith(tx.QueryRow(ctx, `UPDATE assets s SET status = 'ready', size = $2, sniffed_type = $3, sha256 = $4, kind = $5, variants = $6, width = $7, height = $8
			WHERE id = $1 RETURNING `+assetCols, id, r.Size, r.SniffedType, r.SHA256, r.Kind, vb, w, h))
		if err != nil {
			return err
		}
		_, err = emit(ctx, tx, roomID, "", "asset.ready", a)
		return err
	})
	return a, err
}

// ListAssets lists a room's ready files, newest first.
func (s *Store) ListAssets(ctx context.Context, roomID string, before time.Time, limit int) ([]Asset, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if before.IsZero() {
		before = time.Now().Add(time.Hour)
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+assetCols+` FROM assets s WHERE s.room_id = $1 AND s.status = 'ready' AND s.created_at < $2
		ORDER BY s.created_at DESC LIMIT $3`, roomID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Asset, error) { return scanAssetWith(r) })
}

// DeleteAsset removes an asset's row and refunds its bytes, returning the
// asset so the caller can delete its objects.
func (s *Store) DeleteAsset(ctx context.Context, id string) (Asset, error) {
	return s.deleteAsset(ctx, id, "")
}

// DeletePendingAsset is DeleteAsset for an upload that failed: a file that is
// ready is ErrNotFound, and stays.
func (s *Store) DeletePendingAsset(ctx context.Context, id string) (Asset, error) {
	return s.deleteAsset(ctx, id, "pending")
}

func (s *Store) deleteAsset(ctx context.Context, id, status string) (Asset, error) {
	var a Asset
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		a, err = scanAssetWith(tx.QueryRow(ctx, `DELETE FROM assets s WHERE s.id = $1 AND ($2 = '' OR s.status = $2) RETURNING `+assetCols, id, status))
		if err != nil {
			return err
		}
		if a.Status == "ready" {
			total := a.Size
			for _, v := range a.Variants {
				total += v.Size
			}
			if _, err := tx.Exec(ctx, `UPDATE rooms SET bytes_used = GREATEST(bytes_used - $2, 0) WHERE id = $1`, a.RoomID, total); err != nil {
				return err
			}
		}
		_, err = emit(ctx, tx, a.RoomID, "", "asset.deleted", map[string]any{"id": a.ID})
		return err
	})
	return a, err
}

// AllAssets returns every asset of a room, for deleting the room's storage.
func (s *Store) AllAssets(ctx context.Context, roomID string) ([]Asset, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+assetCols+` FROM assets s WHERE s.room_id = $1`, roomID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Asset, error) { return scanAssetWith(r) })
}

// DropAssetRow deletes an asset row without events, used by room deletion.
func (s *Store) DropAssetRow(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM assets WHERE id = $1`, id)
	return err
}

// StalePending lists uploads that never completed.
func (s *Store) StalePending(ctx context.Context, olderThan time.Duration) ([]Asset, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+assetCols+` FROM assets s WHERE s.status = 'pending' AND s.created_at < now() - $1::interval LIMIT 100`, olderThan.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Asset, error) { return scanAssetWith(r) })
}

// ErrDailyLimit means a room has taken its 24-hour upload allowance.
var ErrDailyLimit = errors.New("store: room daily upload limit reached")

// UploadedSince sums the bytes uploaded (or being uploaded) to a room within d.
func (s *Store) UploadedSince(ctx context.Context, roomID string, d time.Duration) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM assets WHERE room_id = $1
		AND created_at > now() - make_interval(secs => $2)`, roomID, int(d.Seconds())).Scan(&n)
	return n, err
}
