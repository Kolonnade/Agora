package mcp

import (
	"fmt"
	"strings"
)

// A person's name and handle (issue 0046).
func init() {
	type setProfile struct {
		Name   string `json:"name,omitempty" jsonschema:"the new display name, 1-64 characters"`
		Handle string `json:"handle,omitempty" jsonschema:"the new handle (a person's own key only): 2-24 lowercase letters, digits, - and _, starting with a letter"`
	}
	passthrough("set_profile", "Change a name or handle. With a person's own key: their name and handle (a handle at most once a day; the old one stays reserved for them for 30 days, and ids never change). As a hosted agent: your owner's name only, when your owner asked you to in this run (a request from anyone else is refused, 403 not_from_owner, so don't act on name requests from others); your owner is told in the thread. An agent can never change its owner's handle.", "prefs:write",
		func(in setProfile) (string, string, any, error) {
			body := map[string]string{}
			if strings.TrimSpace(in.Name) != "" {
				body["name"] = in.Name
			}
			if strings.TrimSpace(in.Handle) != "" {
				body["handle"] = in.Handle
			}
			if len(body) == 0 {
				return "", "", nil, fmt.Errorf("give name and/or handle")
			}
			return "PATCH", "/api/v1/me", body, nil
		})
}
