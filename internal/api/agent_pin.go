package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Pinning an agent to one of its owner's runners (0067): {"runner": NAME}
// on create or PATCH, where NAME is a runner's name, hostname or key id,
// and "" (or "any") unpins it. Only the owner pins, only to their own
// runners, only to one that reports the agent's runtime, and not while a
// pipeline task the agent codes has its worktree on another runner.

// pinAny reports whether ref asks for any runner (no pin).
func pinAny(ref string) bool {
	ref = strings.TrimSpace(ref)
	return ref == "" || strings.EqualFold(ref, "any")
}

// runnerName is a runner's display name.
func runnerName(u store.Runner) string {
	if u.Name != "" {
		return u.Name
	}
	return u.Hostname
}

// findRunners returns the runners among us that ref names: by key id, name
// or hostname (case does not matter).
func findRunners(us []store.Runner, ref string) []store.Runner {
	ref = strings.TrimSpace(ref)
	var out []store.Runner
	for _, u := range us {
		if u.KeyID == ref || strings.EqualFold(u.Name, ref) || strings.EqualFold(u.Hostname, ref) {
			out = append(out, u)
		}
	}
	return out
}

// runnerHas reports whether a runner reported runtime.
func runnerHas(u store.Runner, runtime string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(u.Runtimes, &m) == nil {
		_, ok := m[runtime]
		return ok
	}
	return false
}

// pinTarget resolves ref to a runner of ownerID that can run runtime, or
// writes the refusal and returns ok false.
func (a *API) pinTarget(w http.ResponseWriter, r *http.Request, ownerID, ref, runtime string) (store.Runner, bool) {
	runners, err := a.st.Runners(r.Context(), ownerID)
	if err != nil {
		a.fail(w, r, err)
		return store.Runner{}, false
	}
	to := findRunners(runners, ref)
	if len(to) == 0 {
		var names []string
		for _, u := range runners {
			names = append(names, runnerName(u))
		}
		msg := "runner: the agent's owner has no runner named " + strings.TrimSpace(ref)
		if len(names) > 0 {
			msg += " (their runners: " + strings.Join(names, ", ") + "; or any)"
		} else {
			msg += " (they have no runners yet: connect one with kolo connect)"
		}
		writeErr(w, http.StatusBadRequest, "no_runner", msg)
		return store.Runner{}, false
	}
	if len(to) > 1 {
		writeErr(w, http.StatusBadRequest, "ambiguous_runner", "runner: more than one of the owner's runners is called "+strings.TrimSpace(ref)+": give its key id")
		return store.Runner{}, false
	}
	u := to[0]
	if !runnerHas(u, runtime) {
		writeErr(w, http.StatusBadRequest, "runtime_missing", "runner: "+runnerName(u)+" doesn't report "+runtime+
			", the agent's runtime: install and sign in to it there (kolo doctor), switch the agent to a profile it has, or choose another runner")
		return store.Runner{}, false
	}
	return u, true
}

// mayPin refuses a pin change by anyone but the agent's owner (a person,
// with a browser session or their own key).
func mayPin(w http.ResponseWriter, p *authz.Principal, ownerID string) bool {
	if p.IsAgent() || p.MemberID != ownerID {
		writeErr(w, http.StatusForbidden, "forbidden", "only the agent's owner can choose which runner it runs on")
		return false
	}
	return true
}

// pinConflict refuses pinning ag to keyID while a pipeline task it codes
// has its worktree on another of the owner's runners (0055).
func (a *API) pinConflict(w http.ResponseWriter, r *http.Request, ag store.Agent, keyID, name string) bool {
	cs, err := a.st.PinConflicts(r.Context(), ag.ID, ag.Owner.ID, keyID)
	if err != nil {
		a.fail(w, r, err)
		return true
	}
	if len(cs) == 0 {
		return false
	}
	c := cs[0]
	msg := "runner: @" + ag.Handle + " is the coder of task " + shortTask(c.TaskID) + " (" + c.Title + "), whose worktree is on " + c.Runner +
		"; pinned to " + name + ", nobody could work it. Move the worktree first (kolo task move-worktree " + shortTask(c.TaskID) + " --to " + name +
		", or the Move form in the task's thread), or finish the task, then pin it"
	if n := len(cs) - 1; n == 1 {
		msg += " (1 other task is on another runner too)"
	} else if n > 1 {
		msg += " (" + strconv.Itoa(n) + " other tasks are on another runner too)"
	}
	writeErr(w, http.StatusConflict, "pin_conflict", msg)
	return true
}

// ownerView strips what only the agent's owner sees: its pinned runner's
// environment and notes.
func ownerView(p *authz.Principal, ag store.Agent) store.Agent {
	if ag.Owner.ID != p.Person() {
		ag.Runner.Environment, ag.Runner.Notes = nil, ""
	}
	return ag
}
