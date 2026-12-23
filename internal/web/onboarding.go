package web

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// A guided start for new people (0106): the starter room made when a new
// person finishes Welcome, its Getting started card, and the one-step
// setup agent page.

// makeStarterRoom asks the API for the person's starter room, right after
// Welcome. A failure is logged, never shown: Welcome itself succeeded.
func (u *UI) makeStarterRoom(r *http.Request, v *viewer) {
	if res := u.apiCall(r, "POST", "/api/v1/me/starter-room", nil); !res.OK() {
		u.log.Warn("starter room", "member", v.M.ID, "status", res.Status, "err", res.Message())
	}
}

// onboardingCard is the Getting started card at the top of the starter
// room, while the person has steps left.
type onboardingCard struct {
	Stage       string
	Done        int // steps done, of 3
	Connected   bool
	Runners     int
	Install     string
	SetupAgent  string // handle, once made
	CanSetup    bool   // the setup agent button
	PinsURL     string
	SetupAction string
}

// starterCard is the Getting started card for rm, when rm is the
// viewer's starter room and they have steps left; else nil.
func (u *UI) starterCard(ctx context.Context, v *viewer, rm store.Room) *onboardingCard {
	if rm.OwnerID != v.M.ID || rm.Name != api.StarterRoomName || rm.Retired() {
		return nil
	}
	if id, err := u.st.StarterRoomOf(ctx, v.M.ID); err != nil || id != rm.ID {
		return nil
	}
	o, err := u.st.OnboardingOf(ctx, v.M.ID)
	if err != nil || o.Stage == store.StageDone {
		return nil
	}
	c := &onboardingCard{Stage: o.Stage, Connected: o.Runners > 0, Runners: o.Runners, Install: api.InstallCommand(u.cfg.BaseURL),
		PinsURL: roomURL(rm.Slug) + "/pins", SetupAction: "/agents/new/setup"}
	if o.SetupAgent != nil {
		c.SetupAgent = *o.SetupAgent
		c.Done++
	} else {
		c.CanSetup = true
	}
	if c.Connected {
		c.Done++
	}
	return c
}

type setupAgentData struct {
	Existing string // the setup agent's handle, when there is one
	Starter  string // the starter room's slug
	Install  string
	Runners  int
	Scopes   []string
	Error    string
	Choice   api.SetupChoice
	App      string // the choice's app, by name
}

// setupAgentPage explains the setup agent and makes it with one button.
func (u *UI) setupAgentPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderSetupAgent(w, r, v, http.StatusOK, "")
}

func (u *UI) renderSetupAgent(w http.ResponseWriter, r *http.Request, v *viewer, status int, errMsg string) {
	o, err := u.st.OnboardingOf(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d := setupAgentData{Install: api.InstallCommand(u.cfg.BaseURL), Runners: o.Runners, Scopes: api.SetupAgentScopes(), Error: errMsg}
	if o.SetupAgent != nil {
		d.Existing = *o.SetupAgent
	} else {
		d.Choice = api.SetupChoiceFor(r.Context(), u.st, v.M.ID, "")
		d.App = api.RuntimeName(d.Choice.Runtime)
		if !d.Choice.Found {
			// Its app and model depend on what the computer has: wait for
			// the first report, which comes seconds after connecting (0213).
			wait := "10"
			if o.Runners > 0 {
				wait = "3"
			}
			w.Header().Set("Refresh", wait+"; url=/agents/new/setup")
		}
	}
	if o.StarterRoom != nil {
		d.Starter = *o.StarterRoom
	}
	p := &page{Title: "Setup agent · Agora", Me: &v.M, Heading: "Create the setup agent", Data: d}
	if p.Side, _, err = u.sidebar(r.Context(), v, "", "agents"); err != nil {
		u.serverError(w, r, err)
		return
	}
	u.render(w, r, status, "setup_agent", p)
}

// createSetupAgent makes the setup agent through the API, then opens the
// starter room (where it now is) or the agent's page.
func (u *UI) createSetupAgent(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/agents/setup", nil)
	if res.Status >= 500 {
		u.apiFailure(w, r, res)
		return
	}
	if !res.OK() {
		u.renderSetupAgent(w, r, v, http.StatusUnprocessableEntity, res.Message()+".")
		return
	}
	var out struct {
		Agent struct {
			Handle string `json:"handle"`
		} `json:"agent"`
		Room string `json:"room"`
	}
	_ = res.Decode(&out)
	if out.Room != "" {
		http.Redirect(w, r, roomURL(out.Room), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(out.Agent.Handle), http.StatusSeeOther)
}
