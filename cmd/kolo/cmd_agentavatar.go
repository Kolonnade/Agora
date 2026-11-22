package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// `kolo agents avatar <agent> <file> | --asset <id> | --clear` (0047) sets or
// removes a hosted agent's avatar. It needs agents:avatar or agents:manage.

// avatarTypes are the image types Agora accepts for an avatar, by extension.
var avatarTypes = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}

func cmdAgentAvatar(a *app, args []string) error {
	f := newFlags("agents avatar")
	remove := f.Bool("clear", false, "remove the avatar")
	asset := f.String("asset", "", "use an image file already uploaded to a room, by its asset id")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	usage := "usage: kolo agents avatar <agent> <file> | --asset <id> | --clear"
	n := 0
	for _, set := range []bool{len(pos) == 2, *asset != "", *remove} {
		if set {
			n++
		}
	}
	if len(pos) < 1 || len(pos) > 2 || n != 1 {
		return usagef("%s", usage)
	}
	handle := strings.TrimLeft(pos[0], "@")
	path := "/api/v1/agents/" + url.PathEscape(handle) + "/avatar"
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	if *remove {
		if _, err := c.JSON(a.ctx, "DELETE", path, nil, nil); err != nil {
			return err
		}
		a.printf("@%s: avatar removed\n", handle)
		return nil
	}
	var raw []byte
	if *asset != "" {
		raw, err = c.JSON(a.ctx, "PUT", path, map[string]string{"asset_id": *asset}, nil)
	} else {
		raw, err = putAvatarFile(a, c, path, pos[1])
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	var out struct {
		Agent struct {
			Handle string `json:"handle"`
			Avatar string `json:"avatar"`
		} `json:"agent"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Agent.Handle == "" {
		out.Agent.Handle = handle
	}
	a.printf("@%s: avatar set\n", out.Agent.Handle)
	return nil
}

// putAvatarFile uploads a local image as the avatar. The server checks the
// type and size again and re-encodes it.
func putAvatarFile(a *app, c *client.Client, path, file string) ([]byte, error) {
	ct, ok := avatarTypes[strings.ToLower(filepath.Ext(file))]
	if !ok {
		return nil, usagef("%s: an avatar must be a .png, .jpg, .gif or .webp file", file)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", ct)
	resp, err := c.Request(a.ctx, "PUT", path, bytes.NewReader(b), int64(len(b)), h)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
