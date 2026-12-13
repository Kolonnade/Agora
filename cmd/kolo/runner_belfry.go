package main

import (
	"context"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// useBelfry points the live runtime hosts at this Mac's Belfry (0179),
// when its local tier answers; otherwise they stay the runner's children
// (Linux, no Belfry, or a Belfry too old for client, tags and
// descriptions).
func useBelfry(ctx context.Context, m *runtimehost.Manager, socket string, logf func(string, ...any)) {
	cands := belfry.Candidates()
	if socket != "" {
		cands = []string{socket}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, info, err := belfry.Find(ctx, cands)
	if err != nil {
		logf("live runtimes: hosts run as the runner's children (%v)", err)
		return
	}
	for _, need := range []string{"terminals.client", "terminals.tags", "terminals.description", "terminals.status"} {
		if !info.Has(need) {
			logf("live runtimes: Belfry at %s lacks %s; hosts run as the runner's children", c.Socket, need)
			return
		}
	}
	m.Belfry = c
	watch := "no watch links: Belfry's web UI is off"
	if st, err := c.Status(ctx); err == nil {
		m.WatchOrigin = st.Origin
		switch {
		case belfry.WatchURL(st.Origin, "x") != "":
			watch = "watch links at " + st.Origin
		case st.Origin != "":
			watch = "no watch links: Belfry's web UI is local only (" + st.Origin + "), and Agora links only to tailnet addresses"
		}
	}
	logf("live runtimes: hosts run in Belfry terminals (%s instance, %s; %s)", orDefault(info.Instance, "prod"), c.Socket, watch)
}
