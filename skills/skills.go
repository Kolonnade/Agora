// Package skills holds the agent skills Agora publishes (0056): agora/ is
// the canonical copy of the Agora skill (SKILL.md and references/) that
// teaches a developer's own agent (Claude Code, Codex, OpenCode) to operate
// Agora and kolo. The server serves it, embedded in its binary, at
// /skills/agora/<file>, as /skills/agora.tar.gz and with a manifest at
// /skills/agora.json, so the skill always matches the server's build;
// `kolo skill install` and `kolo skill update` fetch it from there.
package skills

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	agora "github.com/Kolonnade/Agora"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

var files = agora.Skills

// Name is the one skill published today.
const Name = "agora"

// File is one file of a skill.
type File struct {
	Path   string `json:"path"` // relative to the skill's folder, with /
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

// Manifest describes a skill: its files and a digest of them all, which
// changes whenever any file does.
type Manifest struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	// Server is the server build that serves it.
	Server string `json:"server,omitempty"`
	Files  []File `json:"files"`
	// Tarball and Base are the paths to fetch it from.
	Tarball string `json:"tarball"`
	Base    string `json:"base"`
}

// Files returns the skill's files by path.
func Files(name string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(files, "skills/"+name, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(p, "skills/"+name+"/")] = b
		return nil
	})
	return out, err
}

// Digest is the digest of a set of files: SHA-256 over each path and its
// SHA-256, in path order. kolo computes it the same way over an installed
// copy to see whether it is current.
func Digest(fs map[string][]byte) (string, []File) {
	paths := make([]string, 0, len(fs))
	for p := range fs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	var list []File
	for _, p := range paths {
		s := sha256.Sum256(fs[p])
		hx := hex.EncodeToString(s[:])
		h.Write([]byte(p + "\x00" + hx + "\n"))
		list = append(list, File{Path: p, SHA256: hx, Size: len(fs[p])})
	}
	return hex.EncodeToString(h.Sum(nil)), list
}

// Build returns the skill's manifest and its tarball: a gzipped tar of
// <name>/<file>, with fixed times and modes so it is the same every build.
func Build(name, server string) (*Manifest, []byte, error) {
	fsm, err := Files(name)
	if err != nil {
		return nil, nil, err
	}
	sum, list := Digest(fsm)
	m := &Manifest{Name: name, SHA256: sum, Server: server, Files: list,
		Tarball: "/skills/" + name + ".tar.gz", Base: "/skills/" + name + "/"}
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	gz.ModTime = time.Unix(0, 0)
	tw := tar.NewWriter(gz)
	for _, f := range list {
		hdr := &tar.Header{Name: name + "/" + f.Path, Mode: 0o644, Size: int64(f.Size), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, nil, err
		}
		if _, err := tw.Write(fsm[f.Path]); err != nil {
			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, nil, err
	}
	return m, buf.Bytes(), nil
}

// Handler serves the published skills, publicly: GET /skills/ (a list),
// /skills/<name>.json (the manifest), /skills/<name>.tar.gz and
// /skills/<name>/<file>. server is the server's build, shown in the
// manifest.
func Handler(server string) http.Handler {
	m, tarball, err := Build(Name, server)
	fsm, _ := Files(Name)
	mj, _ := json.MarshalIndent(m, "", "  ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			http.Error(w, "skills unavailable", http.StatusInternalServerError)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/skills/")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch {
		case p == "" || p == "index.json":
			writeJSON(w, map[string]any{"skills": []any{map[string]string{"name": m.Name, "sha256": m.SHA256,
				"manifest": "/skills/" + m.Name + ".json", "tarball": m.Tarball, "base": m.Base}}})
		case p == Name+".json":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"`+m.SHA256+`"`)
			_, _ = w.Write(append(mj, '\n'))
		case p == Name+".tar.gz":
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+Name+`.tar.gz"`)
			w.Header().Set("ETag", `"`+m.SHA256+`"`)
			_, _ = w.Write(tarball)
		case p == Name || p == Name+"/":
			http.Redirect(w, r, "/skills/"+Name+"/SKILL.md", http.StatusFound)
		case strings.HasPrefix(p, Name+"/"):
			rel := path.Clean(strings.TrimPrefix(p, Name+"/"))
			b, ok := fsm[rel]
			if !ok {
				http.NotFound(w, r)
				return
			}
			ct := "text/plain; charset=utf-8"
			if strings.HasSuffix(rel, ".md") {
				ct = "text/markdown; charset=utf-8"
			}
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.MarshalIndent(v, "", "  ")
	_, _ = w.Write(append(b, '\n'))
}
