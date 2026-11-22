package authz

import "testing"

func TestGrants(t *testing.T) {
	for _, tc := range []struct {
		held []Scope
		s    Scope
		want bool
	}{
		{[]Scope{AgentsAvatar}, AgentsAvatar, true},
		{[]Scope{AgentsManage}, AgentsAvatar, true},
		{[]Scope{AgentsAvatar}, AgentsManage, false},
		{[]Scope{RoomsRead}, AgentsAvatar, false},
		{nil, AgentsAvatar, false},
	} {
		if got := Grants(tc.held, tc.s); got != tc.want {
			t.Errorf("Grants(%v, %s) = %v", tc.held, tc.s, got)
		}
	}
	p := &Principal{MemberID: "m", KeyID: "k", Scopes: []Scope{AgentsManage}}
	if !p.Has(AgentsAvatar) {
		t.Error("agents:manage key lacks agents:avatar")
	}
	if !ValidAgentScope(string(AgentsAvatar)) || ScopeInfo[AgentsAvatar] == "" {
		t.Error("agents:avatar not a valid agent scope with a description")
	}
}
