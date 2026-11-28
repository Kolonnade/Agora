package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/agentrisk"
)

// Full-access warnings (0107) on the agent's page and card, the room's
// members list, and Agents → Activity, for the agent's owner. Each shows
// its fixes as buttons and a Dismiss button (7 days, for this person).
// The warnings come from the API (warnings[] on the agent); the buttons
// post here, and the change goes through PATCH /api/v1/agents/{agent}.

// warningView is one warning as the templates show it.
type warningView struct {
	Kind, Title, Message string
	Handle               string
	// Compact leaves the message out (cards, rows, members, activity).
	Compact bool
	// FixAction and DismissAction are the forms' targets; Back is where
	// they return to.
	FixAction, DismissAction, Back string
	Fixes                          []fixView
}

type fixView struct {
	Action, Label, Value string
}

// warningViews are the warnings not dismissed, ready to render.
func warningViews(ws []agentrisk.Warning, handle, back string, compact bool) []warningView {
	var out []warningView
	base := "/agents/" + url.PathEscape(handle)
	for _, w := range agentrisk.Active(ws) {
		v := warningView{Kind: w.Kind, Title: w.Title, Message: w.Message, Handle: handle, Compact: compact,
			FixAction: base + "/fix", DismissAction: base + "/warnings/" + url.PathEscape(w.Kind) + "/dismiss", Back: back}
		for _, f := range w.Fixes {
			fv := fixView{Action: f.Action, Label: f.Label}
			if m, ok := f.Patch["model"].(string); ok {
				fv.Value = m
			}
			v.Fixes = append(v.Fixes, fv)
		}
		out = append(out, v)
	}
	return out
}

// withBack sets where the warnings' forms return to.
func withBack(ws []warningView, back string) []warningView {
	for i := range ws {
		ws[i].Back = back
	}
	return ws
}

// riskBack is where a fix or dismissal returns: the page it came from,
// with done set so the agents pages say what happened.
func riskBack(r *http.Request, handle, done string) string {
	back := localNext(r.PostFormValue("back"), "/agents/"+url.PathEscape(handle))
	frag := ""
	if i := strings.IndexByte(back, '#'); i >= 0 {
		back, frag = back[:i], back[i:]
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	return back + sep + "done=" + done + frag
}

// fixAgentRisk applies one of a warning's fixes: only I can wake it, lower
// access to workspace, or switch to an Opus-level model.
func (u *UI) fixAgentRisk(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	var body map[string]string
	switch r.PostFormValue("action") {
	case "owner_only":
		body = map[string]string{"mention_policy": agentrisk.PolicyOwnerOnly}
	case "workspace":
		body = map[string]string{"access": "workspace"}
	case "model":
		m := strings.TrimSpace(r.PostFormValue("model"))
		if !agentrisk.IsCapable("", m) {
			u.renderError(w, r, http.StatusBadRequest, errPage{Status: "[FAIL] 400 bad request", Title: "That is not an Opus-level model.", Lede: "Go back and choose another."})
			return
		}
		body = map[string]string{"model": m}
	default:
		u.renderError(w, r, http.StatusBadRequest, errPage{Status: "[FAIL] 400 bad request", Title: "Agora doesn't know that fix.", Lede: "Go back and try again."})
		return
	}
	res := u.apiCall(r, "PATCH", "/api/v1/agents/"+url.PathEscape(ref), body)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, riskBack(r, ref, "risk-fixed"), http.StatusSeeOther)
}

// dismissAgentRisk hides one warning for 7 days, for the viewer.
func (u *UI) dismissAgentRisk(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	res := u.apiCall(r, "POST", "/api/v1/agents/"+url.PathEscape(ref)+"/warnings/"+url.PathEscape(r.PathValue("kind"))+"/dismiss", nil)
	if !res.OK() && res.Status != http.StatusConflict {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, riskBack(r, ref, "risk-dismissed"), http.StatusSeeOther)
}
