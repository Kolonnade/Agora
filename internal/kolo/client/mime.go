package client

import (
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

// common covers types agents upload often that system MIME tables
// (consulted by mime.TypeByExtension) miss or get wrong across platforms.
var common = map[string]string{
	".md":       "text/markdown; charset=utf-8",
	".markdown": "text/markdown; charset=utf-8",
	".diff":     "text/x-diff; charset=utf-8",
	".patch":    "text/x-diff; charset=utf-8",
	".txt":      "text/plain; charset=utf-8",
	".log":      "text/plain; charset=utf-8",
	".csv":      "text/csv; charset=utf-8",
	".tsv":      "text/tab-separated-values; charset=utf-8",
	".json":     "application/json",
	".jsonl":    "application/jsonl",
	".ndjson":   "application/x-ndjson",
	".yaml":     "application/yaml",
	".yml":      "application/yaml",
	".toml":     "application/toml",
	".go":       "text/x-go; charset=utf-8",
	".py":       "text/x-python; charset=utf-8",
	".rs":       "text/x-rust; charset=utf-8",
	".swift":    "text/x-swift; charset=utf-8",
	".ts":       "text/x-typescript; charset=utf-8",
	".tsx":      "text/x-typescript; charset=utf-8",
	".sh":       "text/x-shellscript; charset=utf-8",
	".sql":      "application/sql",
	".pdf":      "application/pdf",
	".zip":      "application/zip",
	".png":      "image/png",
	".jpg":      "image/jpeg",
	".jpeg":     "image/jpeg",
	".gif":      "image/gif",
	".webp":     "image/webp",
	".heic":     "image/heic",
	".svg":      "image/svg+xml",
	".html":     "text/html; charset=utf-8",
	".htm":      "text/html; charset=utf-8",
	".gz":       "application/gzip",
	".tgz":      "application/gzip",
	".tar":      "application/x-tar",
	".mp4":      "video/mp4",
	".mov":      "video/quicktime",
	".mp3":      "audio/mpeg",
	".wav":      "audio/wav",
}

// DetectType picks a MIME type for a file: from its extension (kolo's
// table, then mime.TypeByExtension), else by sniffing its first bytes with
// http.DetectContentType.
func DetectType(name string, head []byte) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext != "" {
		if t, ok := common[ext]; ok {
			return t
		}
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
	}
	if len(head) > 512 {
		head = head[:512]
	}
	return http.DetectContentType(head)
}

// DetectFile is DetectType for an open file, which it rewinds.
func DetectFile(f io.ReadSeeker, name string) (string, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return DetectType(name, head[:n]), nil
}
