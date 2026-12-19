package main

import (
	"context"
	"fmt"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// useBelfry points the live runtime hosts at this Mac's Belfry (0179),
// when its local tier answers; otherwise they stay the runner's children
// (Linux, no Belfry, or a Belfry too old for client, tags and
// descriptions). Either way the manager can look for Belfry again (0196):
// when its socket stops answering (Belfry quit, or moved its socket, as
// Belfry.app's move from Belfry/run to co.sstools.Belfry/run did), and,
// at most once a minute, while it has none.
func useBelfry(ctx context.Context, m *runtimehost.Manager, socket string, logf func(string, ...any)) {
	m.Find = func(ctx context.Context) (*belfry.Client, string, error) {
		c, origin, _, err := findBelfry(ctx, socket)
		return c, origin, err
	}
	c, origin, watch, err := findBelfry(ctx, socket)
	if err != nil {
		logf("live runtimes: hosts run as the runner's children (%v)", err)
		return
	}
	m.Belfry, m.WatchOrigin = c, origin
	logf("live runtimes: hosts run in Belfry terminals (%s; %s)", c.Socket, watch)
}

// findBelfry finds a Belfry that has what kolo needs: the given socket,
// else the usual places. watch says what its watch links will be.
func findBelfry(ctx context.Context, socket string) (c *belfry.Client, origin, watch string, err error) {
	cands := belfry.Candidates()
	if socket != "" {
		cands = []string{socket}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, info, err := belfry.Find(ctx, cands)
	if err != nil {
		return nil, "", "", err
	}
	for _, need := range []string{"terminals.client", "terminals.tags", "terminals.description", "terminals.status"} {
		if !info.Has(need) {
			return nil, "", "", fmt.Errorf("Belfry at %s lacks %s", c.Socket, need)
		}
	}
	watch = "no watch links: Belfry's web UI is off"
	if st, err := c.Status(ctx); err == nil {
		origin = st.Origin
		switch {
		case belfry.WatchURL(st.Origin, "x") != "":
			watch = "watch links at " + st.Origin
		case st.Origin != "":
			watch = "no watch links: Belfry's web UI is local only (" + st.Origin + "), and Agora links only to tailnet addresses"
		}
	}
	return c, origin, orDefault(info.Instance, "prod") + " instance, " + watch, nil
}
