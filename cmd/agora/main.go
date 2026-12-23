// Command agora runs the Agora server.
//
//	agora serve     run the server (migrates first)
//	agora setup-link  print a link that creates the first account, or recovers one
//	agora laya      list, add or remove Laya decision servers
//	agora migrate   apply database migrations and exit
//	agora vapid-keys  print a new VAPID key pair for Web Push
//	agora version   print the version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/config"
	"github.com/Kolonnade/Agora/internal/db"
	"github.com/Kolonnade/Agora/internal/server"
	"github.com/Kolonnade/Kampanile/vapid"
)

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "migrate":
		err = migrate()
	case "setup-link":
		err = setupLink(os.Args[2:], os.Stdout)
	case "laya":
		err = laya(os.Args[2:])
	case "vapid-keys":
		err = vapidKeys()
	case "version", "-v", "--version":
		fmt.Println("agora", server.Version)
	default:
		fmt.Fprintln(os.Stderr, "usage: agora [serve|setup-link|laya|migrate|vapid-keys|version]")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agora:", err)
		os.Exit(1)
	}
}

func logger() *slog.Logger {
	lvl := slog.LevelInfo
	switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

func migrate() error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	return db.Migrate(ctx, pool)
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logger()
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	srv, err := server.New(ctx, cfg, pool, log)
	if err != nil {
		return err
	}
	defer srv.Close()
	srv.Run(ctx)

	hs := &http.Server{
		Addr:              "127.0.0.1:" + cfg.Port,
		Handler:           srv.Handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	if h := os.Getenv("LISTEN_HOST"); h != "" {
		hs.Addr = h + ":" + cfg.Port
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("agora listening", "addr", hs.Addr, "base_url", cfg.BaseURL, "version", server.Version)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return hs.Shutdown(shut)
}

// vapidKeys prints a new VAPID key pair for Web Push, as env lines. Make it
// once per deployment and keep it: changing it invalidates every browser's
// subscription (docs/configuration.md#web-push).
func vapidKeys() error {
	k, err := vapid.Generate()
	if err != nil {
		return err
	}
	fmt.Print(k.Env())
	return nil
}
