package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// A team without a working lead (0063). The server wakes the lead on the
// team owner's behalf when tasks stall, runs end and rooms go quiet;
// without one those land in the owner's inbox. The team page, the team's
// rooms and their Tasks tabs warn the owner, who alone can set the lead.

// leadWarnCookie prefixes the cookie that dismisses a team's lead warning
// for leadWarnFor; its value is the warning dismissed, so a different
// problem shows again.
const (
	leadWarnCookie = "pmwarn-"
	leadWarnFor    = 7 * 24 * time.Hour
)

// leadDismissed reads the dismissed lead warnings from the request's cookies.
func leadDismissed(r *http.Request) map[string]string {
	var out map[string]string
	for _, c := range r.Cookies() {
		if id, ok := strings.CutPrefix(c.Name, leadWarnCookie); ok && id != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[id] = store.LeadWarningValue(c.Value)
		}
	}
	return out
}

// leadChoice is an agent in the team page's lead picker. A disabled one can't
// be the lead, for Reason; GrantURL, for the viewer's own agent missing a
// scope, is where they grant it.
type leadChoice struct {
	Slug, Name string
	Selected   bool
	Disabled   bool
	Reason     string
	GrantURL   string
}

// leadChoices lists the team's agents for the lead picker. The current lead
// stays choosable even when it lacks a scope, so the card still saves;
// the warning says what's wrong with it.
func leadChoices(t store.Team, cands []store.LeadCandidate, v *viewer) []leadChoice {
	var out []leadChoice
	for _, c := range cands {
		ch := leadChoice{Slug: c.Handle, Name: nameOr(c.Name, c.Handle) + " (@" + c.Handle + ")"}
		ch.Selected = t.LeadID != nil && *t.LeadID == c.ID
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

// leadBanner is the warning at the top of the team page and the team's
// rooms. ChooseURL jumps to the picker when some agent can be the lead;
// otherwise Grants lists the viewer's agents to grant the scopes to and
// RosterURL offers the roster.
type leadBanner struct {
	Title, Text string
	ChooseURL   string
	Grants      []leadChoice
	RosterURL   string
	// Dismiss is the form that hides it for a week; Back where it returns.
	Dismiss, Back, Warning string
}

// leadBanner works out the lead warning for team t, as seen by v from back,
// or nil: only the team's owner sees it, and not once dismissed.
func (u *UI) leadBanner(ctx context.Context, v *viewer, t store.Team, back string) *leadBanner {
	if t.Role != "owner" {
		return nil
	}
	warn, cands, err := u.st.TeamLeadWarning(ctx, t)
	if err != nil {
		u.log.Warn("web: lead warning", "team", t.Slug, "err", err)
		return nil
	}
	return newLeadBanner(v, t, warn, cands, back)
}

// newLeadBanner is leadBanner with the team's warning and lead candidates.
func newLeadBanner(v *viewer, t store.Team, warn string, cands []store.LeadCandidate, back string) *leadBanner {
	if t.Role != "owner" || warn == "" || v.LeadDismissed[t.ID] == warn {
		return nil
	}
	b := &leadBanner{Warning: warn, Back: back, Dismiss: teamURL(t.Slug) + "/lead-warning/dismiss",
		Text: "Stalled tasks, finished runs and quiet rooms go to your inbox instead of a lead."}
	lead := ""
	if t.Lead != nil {
		lead = "@" + *t.Lead
	}
	switch warn {
	case store.LeadWarnNoLead:
		b.Title = t.Name + " has no lead"
	case store.LeadWarnMissingScopes:
		b.Title = t.Name + "'s lead, " + lead + ", is missing a scope"
		for _, c := range cands {
			if t.LeadID != nil && c.ID == *t.LeadID {
				b.Title = t.Name + "'s lead, " + lead + ", is missing " + strings.Join(c.Missing, " and ")
			}
		}
		b.Text = "Without it the lead can't manage the team or set its instruction. " + b.Text
	default:
		b.Title = t.Name + "'s lead can't be woken"
		if lead != "" {
			b.Title = t.Name + "'s lead, " + lead + ", can't be woken"
		}
	}
	for _, c := range cands {
		if c.Eligible() && (t.LeadID == nil || c.ID != *t.LeadID) {
			b.ChooseURL = teamURL(t.Slug) + "#s-team-lead"
			return b
		}
	}
	if warn == store.LeadWarnMissingScopes {
		// Granting the lead its scopes clears the warning, even with no
		// other agent to choose.
		b.ChooseURL = teamURL(t.Slug) + "#s-team-lead"
	}
	for _, ch := range leadChoices(t, cands, v) {
		if ch.GrantURL != "" {
			b.Grants = append(b.Grants, ch)
		}
	}
	b.RosterURL = teamURL(t.Slug) + "#s-team-pipeline"
	return b
}

// dismissLeadWarning hides the team's lead warning for a week, in a cookie.
func (u *UI) dismissLeadWarning(w http.ResponseWriter, r *http.Request, v *viewer) {
	t, err := u.st.TeamFor(r.Context(), r.PathValue("team"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	warn := store.LeadWarningValue(r.PostFormValue("warning"))
	switch warn {
	case store.LeadWarnNoLead, store.LeadWarnMissingScopes, store.LeadWarnInactive:
	default:
		warn = store.LeadWarnNoLead
	}
	http.SetCookie(w, &http.Cookie{Name: leadWarnCookie + t.ID, Value: warn, Path: "/", MaxAge: int(leadWarnFor / time.Second),
		HttpOnly: true, Secure: strings.HasPrefix(u.cfg.BaseURL, "https://"), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, localNext(r.PostFormValue("next"), teamURL(t.Slug)), http.StatusSeeOther)
}
