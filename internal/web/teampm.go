package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// A team without a working PM (0063). The server wakes the PM on the
// team owner's behalf when tasks stall, runs end and rooms go quiet;
// without one those land in the owner's inbox. The team page, the team's
// rooms and their Tasks tabs warn the owner, who alone can set the PM.

// pmWarnCookie prefixes the cookie that dismisses a team's PM warning
// for pmWarnFor; its value is the warning dismissed, so a different
// problem shows again.
const (
	pmWarnCookie = "pmwarn-"
	pmWarnFor    = 7 * 24 * time.Hour
)

// pmDismissed reads the dismissed PM warnings from the request's cookies.
func pmDismissed(r *http.Request) map[string]string {
	var out map[string]string
	for _, c := range r.Cookies() {
		if id, ok := strings.CutPrefix(c.Name, pmWarnCookie); ok && id != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[id] = c.Value
		}
	}
	return out
}

// pmChoice is an agent in the team page's PM picker. A disabled one can't
// be the PM, for Reason; GrantURL, for the viewer's own agent missing a
// scope, is where they grant it.
type pmChoice struct {
	Slug, Name string
	Selected   bool
	Disabled   bool
	Reason     string
	GrantURL   string
}

// pmChoices lists the team's agents for the PM picker. The current PM
// stays choosable even when it lacks a scope, so the card still saves;
// the warning says what's wrong with it.
func pmChoices(t store.Team, cands []store.PMCandidate, v *viewer) []pmChoice {
	var out []pmChoice
	for _, c := range cands {
		ch := pmChoice{Slug: c.Handle, Name: nameOr(c.Name, c.Handle) + " (@" + c.Handle + ")"}
		ch.Selected = t.PMID != nil && *t.PMID == c.ID
		if !c.Eligible() {
			ch.Reason = c.Reason()
			ch.Disabled = !ch.Selected
			if c.OwnerID == v.M.ID && len(c.Missing) > 0 {
				ch.GrantURL = agentScopesURL(c.Handle)
			}
		}
		out = append(out, ch)
	}
	return out
}

func agentScopesURL(handle string) string { return "/agents/" + url.PathEscape(handle) + "#a-scopes" }

// pmBanner is the warning at the top of the team page and the team's
// rooms. ChooseURL jumps to the picker when some agent can be the PM;
// otherwise Grants lists the viewer's agents to grant the scopes to and
// RosterURL offers the roster.
type pmBanner struct {
	Title, Text string
	ChooseURL   string
	Grants      []pmChoice
	RosterURL   string
	// Dismiss is the form that hides it for a week; Back where it returns.
	Dismiss, Back, Warning string
}

// pmBanner works out the PM warning for team t, as seen by v from back,
// or nil: only the team's owner sees it, and not once dismissed.
func (u *UI) pmBanner(ctx context.Context, v *viewer, t store.Team, back string) *pmBanner {
	if t.Role != "owner" {
		return nil
	}
	warn, cands, err := u.st.TeamPMWarning(ctx, t)
	if err != nil {
		u.log.Warn("web: pm warning", "team", t.Slug, "err", err)
		return nil
	}
	return newPMBanner(v, t, warn, cands, back)
}

// newPMBanner is pmBanner with the team's warning and PM candidates.
func newPMBanner(v *viewer, t store.Team, warn string, cands []store.PMCandidate, back string) *pmBanner {
	if t.Role != "owner" || warn == "" || v.PMDismissed[t.ID] == warn {
		return nil
	}
	b := &pmBanner{Warning: warn, Back: back, Dismiss: teamURL(t.Slug) + "/pm-warning/dismiss",
		Text: "Stalled tasks, finished runs and quiet rooms go to your inbox instead of a PM."}
	pm := ""
	if t.PM != nil {
		pm = "@" + *t.PM
	}
	switch warn {
	case store.PMWarnNoPM:
		b.Title = t.Name + " has no PM"
	case store.PMWarnMissingScopes:
		b.Title = t.Name + "'s PM, " + pm + ", is missing a scope"
		for _, c := range cands {
			if t.PMID != nil && c.ID == *t.PMID {
				b.Title = t.Name + "'s PM, " + pm + ", is missing " + strings.Join(c.Missing, " and ")
			}
		}
		b.Text = "Without it the PM can't manage the team or set its instruction. " + b.Text
	default:
		b.Title = t.Name + "'s PM can't be woken"
		if pm != "" {
			b.Title = t.Name + "'s PM, " + pm + ", can't be woken"
		}
	}
	for _, c := range cands {
		if c.Eligible() && (t.PMID == nil || c.ID != *t.PMID) {
			b.ChooseURL = teamURL(t.Slug) + "#s-team-pm"
			return b
		}
	}
	if warn == store.PMWarnMissingScopes {
		// Granting the PM its scopes clears the warning, even with no
		// other agent to choose.
		b.ChooseURL = teamURL(t.Slug) + "#s-team-pm"
	}
	for _, ch := range pmChoices(t, cands, v) {
		if ch.GrantURL != "" {
			b.Grants = append(b.Grants, ch)
		}
	}
	b.RosterURL = teamURL(t.Slug) + "#s-team-pipeline"
	return b
}

// dismissPMWarning hides the team's PM warning for a week, in a cookie.
func (u *UI) dismissPMWarning(w http.ResponseWriter, r *http.Request, v *viewer) {
	t, err := u.st.TeamFor(r.Context(), r.PathValue("team"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	warn := r.PostFormValue("warning")
	switch warn {
	case store.PMWarnNoPM, store.PMWarnMissingScopes, store.PMWarnInactive:
	default:
		warn = store.PMWarnNoPM
	}
	http.SetCookie(w, &http.Cookie{Name: pmWarnCookie + t.ID, Value: warn, Path: "/", MaxAge: int(pmWarnFor / time.Second),
		HttpOnly: true, Secure: strings.HasPrefix(u.cfg.BaseURL, "https://"), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, localNext(r.PostFormValue("next"), teamURL(t.Slug)), http.StatusSeeOther)
}
