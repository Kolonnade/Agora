package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestTeamLeadAliases: the team's "PM" became its lead (0069). GET and
// PATCH /teams/{team} answer lead and lead_warning, and still pm and
// pm_warning with their old values; PATCH takes lead, or pm, and both
// only when they agree.
func TestTeamLeadAliases(t *testing.T) {
	e, brennan, _, team, _, _, _ := workRoomSetup(t)
	b := e.As(brennan)
	path := "/api/v1/teams/" + team.Slug
	type out struct {
		Team struct {
			Lead   *string `json:"lead"`
			LeadID *string `json:"lead_id"`
			PM     *string `json:"pm"`
			PMID   *string `json:"pm_id"`
		} `json:"team"`
		LeadWarning *string `json:"lead_warning"`
		PMWarning   *string `json:"pm_warning"`
	}
	check := func(what string, o out, lead, warn, pmWarn string) {
		t.Helper()
		got := ""
		if o.Team.Lead != nil {
			got = *o.Team.Lead
		}
		samePM := (o.Team.PM == nil) == (o.Team.Lead == nil) && (o.Team.PM == nil || *o.Team.PM == *o.Team.Lead) &&
			(o.Team.PMID == nil) == (o.Team.LeadID == nil) && (o.Team.PMID == nil || *o.Team.PMID == *o.Team.LeadID)
		if got != lead || (lead != "" && o.Team.LeadID == nil) || !samePM ||
			o.LeadWarning == nil || *o.LeadWarning != warn || o.PMWarning == nil || *o.PMWarning != pmWarn {
			t.Fatalf("%s: team %+v, lead_warning %v, pm_warning %v; want lead %q, %q, %q", what, o.Team, o.LeadWarning, o.PMWarning, lead, warn, pmWarn)
		}
	}
	var o out
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &o)
	check("set up with lead", o, "paige", "", "")

	// pm, the old name, still clears and sets it.
	o = out{}
	b.Do("PATCH", path, map[string]any{"pm": ""}).Expect(t, http.StatusOK).JSON(t, &o)
	check("pm cleared", o, "", store.LeadWarnNoLead, "no_pm")
	o = out{}
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &o)
	check("GET with no lead", o, "", "no_lead", "no_pm")
	o = out{}
	b.Do("PATCH", path, map[string]any{"pm": "paige"}).Expect(t, http.StatusOK).JSON(t, &o)
	check("pm set", o, "paige", "", "")

	// Both: they must agree (an @ and case don't matter).
	if r := b.Do("PATCH", path, map[string]any{"lead": "elliot", "pm": "paige"}); r.Status != http.StatusBadRequest || r.ErrCode() != "lead_conflict" {
		t.Fatalf("lead and pm disagree: %d %s", r.Status, r.ErrCode())
	}
	if r := b.Do("PATCH", path, map[string]any{"lead": "", "pm": "paige"}); r.Status != http.StatusBadRequest || r.ErrCode() != "lead_conflict" {
		t.Fatalf("lead clears, pm sets: %d %s", r.Status, r.ErrCode())
	}
	o = out{}
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &o)
	check("after the refused PATCHes", o, "paige", "", "")
	o = out{}
	b.Do("PATCH", path, map[string]any{"lead": "@Paige", "pm": "paige"}).Expect(t, http.StatusOK).JSON(t, &o)
	check("lead and pm agree", o, "paige", "", "")

	// The other warnings, under both names.
	if _, err := e.Pool.Exec(context.Background(), `UPDATE agents SET scopes = array_remove(scopes, 'teams:instruct')
		WHERE member_id = (SELECT id FROM members WHERE handle = 'paige')`); err != nil {
		t.Fatal(err)
	}
	o = out{}
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &o)
	check("missing a scope", o, "paige", "lead_missing_scopes", "pm_missing_scopes")
	if _, err := e.Pool.Exec(context.Background(), `UPDATE members SET status = 'disabled' WHERE handle = 'paige'`); err != nil {
		t.Fatal(err)
	}
	o = out{}
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &o)
	check("inactive", o, "paige", "lead_inactive", "pm_inactive")
}

// TestRosterLeadRole: the roster's lead is "lead" (handle <prefix>-lead)
// since 0069; "pm", its old name, still names it in runtimes.
func TestRosterLeadRole(t *testing.T) {
	for _, role := range []string{"lead", "pm"} {
		var in api.RosterRequest
		if err := json.Unmarshal([]byte(`{"runtimes": {"`+role+`": {"runtime": "claude", "model": "claude-haiku-5"}}}`), &in); err != nil {
			t.Fatal(err)
		}
		o, msg := api.RosterOptions(in, "core")
		if msg != "" || o.Overrides["lead"].Model != "claude-haiku-5" {
			t.Fatalf("runtimes %s: %q %+v", role, msg, o.Overrides)
		}
		names, _, err := store.RosterPlan(o)
		if err != nil || len(names) == 0 || names[0] != [2]string{"lead", "core-lead"} {
			t.Fatalf("plan: %v %v", names, err)
		}
	}
	var in api.RosterRequest
	json.Unmarshal([]byte(`{"runtimes": {"boss": {"runtime": "claude"}}}`), &in)
	if _, msg := api.RosterOptions(in, "core"); msg != "runtimes: unknown role boss (lead, planner, coder or reviewer)" {
		t.Fatalf("unknown role: %q", msg)
	}
}
