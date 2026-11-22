package mcp

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The inbox as check_messages and reply (0058) read it.

type inboxMessage struct {
	ID       string  `json:"id"`
	Room     string  `json:"room"`
	ThreadID *string `json:"thread_id"`
	Author   struct {
		Handle string `json:"handle"`
		Name   string `json:"name"`
		Kind   string `json:"kind"`
	} `json:"author"`
	Via *struct {
		Label string `json:"label"`
	} `json:"via"`
	Body        string `json:"body"`
	Attachments []struct {
		ID string `json:"id"`
	} `json:"attachments"`
}

type inboxEntry struct {
	ID        int64         `json:"id"`
	Reason    string        `json:"reason"`
	Room      string        `json:"room"`
	Message   *inboxMessage `json:"message"`
	TaskID    *string       `json:"task_id"`
	CreatedAt time.Time     `json:"created_at"`
}

// inboxItems reads up to limit unacknowledged items after since.
func inboxItems(k call, since int64, limit int) ([]inboxEntry, error) {
	raw, err := k.do("GET", "/api/v1/inbox"+query("since", strconv.FormatInt(max(since, 0), 10), "limit", strconv.Itoa(limit)), nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []inboxEntry `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// excerptLen is how much of a message check_messages shows.
const excerptLen = 280

// excerpt is the start of a body on one line.
func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > excerptLen {
		s = string(r[:excerptLen-1]) + "…"
	}
	return s
}

// summary is an item as check_messages lists it.
func (it inboxEntry) summary() map[string]any {
	out := map[string]any{"inbox_id": it.ID, "reason": it.Reason, "room": it.Room, "created_at": it.CreatedAt}
	if it.TaskID != nil {
		out["task_id"] = *it.TaskID
	}
	if m := it.Message; m != nil {
		thread := m.ID
		if m.ThreadID != nil && *m.ThreadID != "" {
			thread = *m.ThreadID
		}
		from := "@" + m.Author.Handle
		if m.Via != nil && m.Via.Label != "" && m.Author.Kind != "agent" {
			from += "/" + m.Via.Label
		}
		out["message_id"], out["thread_id"], out["from"] = m.ID, thread, from
		if m.Author.Kind == "agent" {
			out["from_agent"] = true
		}
		out["excerpt"] = excerpt(m.Body)
		if len(m.Attachments) > 0 {
			out["attachments"] = len(m.Attachments)
		}
	}
	return out
}
