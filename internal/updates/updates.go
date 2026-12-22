// Package updates checks once a day whether a newer Agora has been released
// (0204). The request tells the website which release this instance runs, and
// nothing else (docs/configuration.md, "Update check").
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/mod/semver"

	"github.com/Kolonnade/Agora/internal/store"
)

const (
	// DefaultURL lists the released versions of Agora and its packages.
	DefaultURL = "https://kolonnade.sstools.co/agora/versions.json"
	// ReleasesURL is where releases and their notes are.
	ReleasesURL = "https://github.com/Kolonnade/Agora/releases"

	every    = 24 * time.Hour
	retry    = time.Hour        // after a check that got no answer
	poll     = 10 * time.Minute // how often to look whether a check is due
	maxBytes = 64 << 10
)

// Checker makes the daily check and says whether an update is available.
type Checker struct {
	Store   *store.Store
	Log     *slog.Logger
	Version string // the running version, as built in
	URL     string // DefaultURL when empty
	HTTP    *http.Client

	latest atomic.Pointer[store.LatestRelease]
}

// Run checks when a check is due, until ctx ends. Every process may run it:
// the database lets one of them check each day.
func (c *Checker) Run(ctx context.Context) {
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		if err := c.RunOnce(ctx); err != nil && ctx.Err() == nil {
			c.Log.Info("update check: no answer; trying again later", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// errAnswered marks a failure in what the website answered: the request was
// made and counted, so the next one waits a day like any other.
var errAnswered = errors.New("unusable answer")

// RunOnce checks if a check is due, then loads the newest known release.
func (c *Checker) RunOnce(ctx context.Context) error {
	due, err := c.Store.ClaimUpdateCheck(ctx, every)
	if err != nil {
		return err
	}
	var failed error
	if due {
		var r store.LatestRelease
		if r, failed = c.fetch(ctx); failed == nil {
			failed = c.Store.SaveLatestRelease(ctx, r)
		} else if !errors.Is(failed, errAnswered) {
			if err := c.Store.RetryUpdateCheck(ctx, c.now().Add(retry), every); err != nil {
				return err
			}
		}
	}
	r, err := c.Store.LatestRelease(ctx)
	if err != nil {
		return err
	}
	c.latest.Store(&r)
	return failed
}

func (c *Checker) now() time.Time {
	if c.Store.Clock != nil {
		return c.Store.Clock()
	}
	return time.Now()
}

func (c *Checker) fetch(ctx context.Context) (store.LatestRelease, error) {
	var none store.LatestRelease
	base := c.URL
	if base == "" {
		base = DefaultURL
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?agora="+url.QueryEscape(c.Version), nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("User-Agent", "Agora/"+c.Version)
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return none, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return none, fmt.Errorf("%w: %s", errAnswered, res.Status)
	}
	var f struct {
		Agora struct {
			Version string `json:"version"`
			Notes   string `json:"notes"`
		} `json:"agora"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxBytes)).Decode(&f); err != nil {
		return none, fmt.Errorf("%w: %v", errAnswered, err)
	}
	v := release(f.Agora.Version)
	if v == "" || semver.Prerelease(f.Agora.Version) != "" {
		return none, fmt.Errorf("%w: no release version", errAnswered)
	}
	r := store.LatestRelease{Version: v, NotesURL: ReleasesURL}
	// The file is not trusted to send admins anywhere else.
	if strings.HasPrefix(f.Agora.Notes, ReleasesURL+"/tag/") {
		r.NotesURL = f.Agora.Notes
	}
	return r, nil
}

// Available returns the newer release and its notes, or "" when this is the
// newest, nothing is known yet, or this build has no release to compare
// (such as "dev" or a bare commit). A nil Checker knows of none.
func (c *Checker) Available() (version, notesURL string) {
	if c == nil {
		return "", ""
	}
	r := c.latest.Load()
	running := release(c.Version)
	if r == nil || r.Version == "" || running == "" || semver.Compare(r.Version, running) <= 0 {
		return "", ""
	}
	return strings.TrimPrefix(r.Version, "v"), r.NotesURL
}

var releaseRE = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)(?:[-+].*)?$`)

// release is the release a version is, or was built after: v1.0.0 for
// "v1.0.0", "1.0.0" and git describe's "v1.0.0-3-gabc1234-dirty".
func release(v string) string {
	m := releaseRE.FindStringSubmatch(v)
	if m == nil || !semver.IsValid("v"+m[1]) {
		return ""
	}
	return "v" + m[1]
}
