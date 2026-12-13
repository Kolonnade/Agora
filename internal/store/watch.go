package store

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Watch links (0182): a run's terminal on the runner's Mac, in Belfry's web
// UI (https://<mac>.<tailnet>.ts.net:<port>/#/t/<id>/observer). Only the
// agent's owner sees it, only while the run is running, and it is never
// embedded: the room opens it in a new tab.

// MaxWatchURLLen is the longest watch link accepted, in bytes.
const MaxWatchURLLen = 512

var (
	tailnetV4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnetV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// CleanWatchURL checks a watch link from a runner: an absolute http or https
// URL to a tailnet host (a MagicDNS name under .ts.net, a short MagicDNS
// name, or a tailnet address in 100.64.0.0/10 or fd7a:115c:a1e0::/48), with
// no user info, no spaces, quotes, angle brackets or control characters,
// and at most MaxWatchURLLen bytes. It returns the link unchanged when it passes. "" is valid and means
// no link.
func CleanWatchURL(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if len(s) > MaxWatchURLLen {
		return "", errors.New("watch_url is longer than 512 bytes")
	}
	for _, c := range s {
		if c <= ' ' || c == 0x7f || c > 0x7e || strings.ContainsRune("\"'<>\\^`{|}", c) {
			return "", errors.New("watch_url has spaces, quotes, control or non-ASCII characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("watch_url is not a URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("watch_url must be an http or https URL")
	}
	if u.Opaque != "" || u.Host == "" {
		return "", errors.New("watch_url must be an absolute URL with a host")
	}
	if u.User != nil {
		return "", errors.New("watch_url must not carry user info")
	}
	if !tailnetHost(u.Hostname()) {
		return "", errors.New("watch_url must point at a tailnet host (*.ts.net, a MagicDNS name or a tailnet address)")
	}
	return s, nil
}

// tailnetHost reports whether h names a host on a tailnet.
func tailnetHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		a = a.Unmap()
		return tailnetV4.Contains(a) || tailnetV6.Contains(a)
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "" || h == "localhost" {
		return false
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if !dnsLabel(l) {
			return false
		}
	}
	if len(labels) == 1 {
		return true // a MagicDNS short name, such as "gordon"
	}
	return len(labels) >= 3 && strings.HasSuffix(h, ".ts.net")
}

func dnsLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for _, c := range l {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// SetRunWatchURL records the watch link of a running run held by
// runnerKeyID ("" clears it) and, when it changed, emits a status upsert so
// the owner's room shows or hides Watch at once. A run that is no longer
// running here is ErrConflict.
func (s *Store) SetRunWatchURL(ctx context.Context, runID, runnerKeyID, watchURL string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var old string
		err := tx.QueryRow(ctx, `SELECT watch_url FROM agent_runs WHERE id = $1 AND runner_key_id = $2 AND status = 'running' FOR UPDATE`,
			runID, runnerKeyID).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return notFound(err)
		}
		if old == watchURL {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_runs SET watch_url = $2 WHERE id = $1`, runID, watchURL); err != nil {
			return err
		}
		return syncRunStatus(ctx, tx, runID)
	})
}
