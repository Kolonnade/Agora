// Package web is the browser UI: server-rendered pages plus a little JS.
package web

import (
	"log/slog"
	"net/http"

	"github.com/Kolonnade/Portiko/rp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// Config wires the UI.
type Config struct {
	Store    *store.Store
	API      *api.API
	RP       *rp.Client
	BaseURL  string
	Log      *slog.Logger
	Version  string
	Insecure bool
}

// UI serves pages.
type UI struct{ cfg Config }

// New returns the UI.
func New(cfg Config) (*UI, error) { return &UI{cfg: cfg}, nil }

// Register mounts the pages.
func (u *UI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Agora"))
	})
}
