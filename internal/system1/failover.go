package system1

import (
	"context"
	"errors"
	"strings"
)

// Failover asks the first server that is up, in order, and moves on to the
// next when one is down, busy or fails. List the fastest server first (a Mac
// with Metal), then slower fallbacks (a Pi on CPU). Every Laya server
// answers the same, so which one answered never changes a decision.
type Failover []*Client

// Ask implements Asker.
func (f Failover) Ask(ctx context.Context, batch map[string]Prompt) (Answers, error) {
	var errs []error
	for _, c := range f {
		if !c.Up() {
			errs = append(errs, ErrDown)
			continue
		}
		a, err := c.Ask(ctx, batch)
		if err == nil {
			return a, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return nil, ErrDown
	}
	return nil, errors.Join(errs...)
}

// NewFailover builds clients from parallel lists of URLs and keys. One key
// applies to every server; otherwise keys pair with URLs by position (an
// empty entry means no key).
func NewFailover(urls, keys []string, inflight int) Failover {
	var f Failover
	for i, u := range urls {
		key := ""
		switch {
		case len(keys) == 1:
			key = keys[0]
		case i < len(keys):
			key = keys[i]
		}
		f = append(f, NewClient(strings.TrimSpace(u), strings.TrimSpace(key), inflight))
	}
	return f
}

// SplitList splits a comma-separated setting, dropping empty items.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
