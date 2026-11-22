package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// roomArchive is a room's zip archive as the API returns it (0033).
type roomArchive struct {
	ID        string     `json:"id"`
	Room      string     `json:"room"`
	Status    string     `json:"status"`
	Size      int64      `json:"size"`
	Error     string     `json:"error"`
	ExpiresAt *time.Time `json:"expires_at"`
	Path      string     `json:"path"`
	URL       string     `json:"url"`
}

// archivePoll is how often --wait asks whether an archive is ready.
var archivePoll = 2 * time.Second

// archiveWaitLimit bounds --wait.
var archiveWaitLimit = 2 * time.Hour

// roomArchiveCmd: kolo room archive <room> [--wait] [-o file.zip].
func roomArchiveCmd(a *app, f *flags, room string, wait bool, out string, force, asJSON bool) error {
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var res struct {
		Archive roomArchive `json:"archive"`
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/rooms/"+client.Esc(room)+"/archives", nil, &res)
	if err != nil {
		return err
	}
	x := res.Archive
	if out != "" {
		wait = true
	}
	if !wait {
		if asJSON {
			return a.printJSON(raw)
		}
		a.printf("preparing a zip archive of #%s (archive %s); you get an inbox item when it is ready, or run kolo room archive %s --wait\n", x.Room, x.ID, x.Room)
		return nil
	}
	if x, err = waitArchive(a, c, room, x); err != nil {
		return err
	}
	if x.Status == "failed" {
		return fmt.Errorf("the archive of #%s failed: %s", x.Room, x.Error)
	}
	if x.Status != "ready" {
		return fmt.Errorf("the archive of #%s is %s", x.Room, x.Status)
	}
	dest := out
	if dest == "" {
		dest = client.SafeFilename(x.Room + "-archive-" + time.Now().Format("2006-01-02") + ".zip")
	}
	n, err := downloadArchive(a, c, x, dest, force)
	if err != nil {
		return err
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"archive": x, "file": dest, "bytes": n})
		return a.printJSON(b)
	}
	if dest != "-" {
		a.printf("saved the archive of #%s to %s (%d bytes); the server keeps it until %s\n", x.Room, dest, n, x.ExpiresAt.Local().Format("2006-01-02 15:04"))
	}
	return nil
}

// waitArchive polls until x is no longer being prepared.
func waitArchive(a *app, c *client.Client, room string, x roomArchive) (roomArchive, error) {
	deadline := time.Now().Add(archiveWaitLimit)
	for x.Status == "preparing" {
		if time.Now().After(deadline) {
			return x, fmt.Errorf("the archive of #%s is still being prepared; try kolo room archive %s --wait again later", x.Room, room)
		}
		select {
		case <-a.ctx.Done():
			return x, a.ctx.Err()
		case <-time.After(archivePoll):
		}
		var list struct {
			Archives []roomArchive `json:"archives"`
		}
		if _, err := c.JSON(a.ctx, "GET", "/api/v1/rooms/"+client.Esc(room)+"/archives", nil, &list); err != nil {
			return x, err
		}
		found := false
		for _, y := range list.Archives {
			if y.ID == x.ID {
				x, found = y, true
			}
		}
		if !found {
			return x, fmt.Errorf("archive %s of #%s is gone", x.ID, x.Room)
		}
	}
	return x, nil
}

func downloadArchive(a *app, c *client.Client, x roomArchive, dest string, force bool) (int64, error) {
	resp, err := c.Request(a.ctx, "GET", x.Path, nil, -1, http.Header{"Accept": {"application/zip"}})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if dest == "-" {
		return io.Copy(a.stdout, resp.Body)
	}
	flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flag = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	w, err := os.OpenFile(dest, flag, 0o644)
	if errors.Is(err, os.ErrExist) {
		return 0, fmt.Errorf("%s exists; use --force to overwrite or -o to choose another name", dest)
	}
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(w, resp.Body)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dest)
	}
	return n, err
}
