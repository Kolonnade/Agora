// Package kolotest is a fake Agora for kolo's tests: just enough of the REST
// API and the WebSocket stream, recording what it was sent.
package kolotest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Key is the API key the fake accepts.
const Key = "agora_TestKey0123456789"

// Request is one recorded request.
type Request struct {
	Method, Path, Query, Auth, ContentType string
	Body                                   []byte
}

// Server is a fake Agora.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	Requests []Request
	Items    []map[string]any // unacknowledged inbox items
	Acked    []int64
	Scopes   []string
	Streams  []string // the since= of each stream connection
	cursor   int64
	conns    []chan []byte
	// DropFirst closes the first stream connection right after hello.
	DropFirst bool
	assets    map[string]map[string]any
	// Onboarding is GET /api/v1/me's onboarding (0106), when set.
	Onboarding map[string]any
}

// New starts a fake server.
func New() *Server {
	s := &Server{Scopes: []string{"rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write"}, cursor: 100, assets: map[string]map[string]any{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) record(r *http.Request) []byte {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.Requests = append(s.Requests, Request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), b})
	s.mu.Unlock()
	return b
}

// Recorded returns a copy of the requests so far.
func (s *Server) Recorded() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.Requests...)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Item builds an inbox item like the real server's.
func Item(id int64, reason, room, body string) map[string]any {
	return map[string]any{
		"id": id, "reason": reason, "room_id": "r-" + room, "room": room, "task_id": nil,
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"message": map[string]any{
			"id": fmt.Sprintf("m-%d", id), "room": room, "seq": id, "thread_id": nil,
			"author": map[string]any{"id": "u1", "handle": "alex", "name": "Alex"},
			"via":    map[string]any{"label": "helper"}, "body": body, "attachments": []any{},
		},
	}
}

// AddItem adds an unacknowledged item without announcing it.
func (s *Server) AddItem(it map[string]any) {
	s.mu.Lock()
	s.Items = append(s.Items, it)
	s.mu.Unlock()
}

// Deliver adds an item and sends its inbox.item event to every stream.
func (s *Server) Deliver(it map[string]any) {
	s.mu.Lock()
	s.Items = append(s.Items, it)
	s.cursor++
	ev, _ := json.Marshal(map[string]any{
		"cursor": s.cursor, "type": "inbox.item", "room": it["room_id"],
		"data":       map[string]any{"inbox_id": it["id"], "key_id": "k1", "reason": it["reason"], "message_id": "m", "task_id": ""},
		"created_at": time.Now().UTC().Format(time.RFC3339),
	})
	conns := append([]chan []byte(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		select {
		case c <- ev:
		default:
		}
	}
}

// StreamCount is the number of stream connections so far.
func (s *Server) StreamCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Streams)
}

// AckedIDs returns the acknowledged ids.
func (s *Server) AckedIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.Acked...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+Key {
		s.record(r)
		writeJSON(w, 401, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "bad key"}})
		return
	}
	p := r.URL.Path
	switch {
	case p == "/api/v1/stream":
		s.stream(w, r)
		return
	}
	body := s.record(r)
	switch {
	case r.Method == "GET" && p == "/api/v1/me":
		writeJSON(w, 200, map[string]any{
			"member":     map[string]any{"id": "u0", "handle": "brennan", "name": "Brennan"},
			"key":        map[string]any{"id": "k1", "label": "fizz", "scopes": s.Scopes, "room_ids": nil, "mention": "@brennan/fizz"},
			"onboarding": s.Onboarding,
		})
	case r.Method == "GET" && p == "/api/v1/rooms":
		writeJSON(w, 200, map[string]any{"rooms": []any{map[string]any{"slug": "general", "name": "General", "unread": 2}}})
	case r.Method == "GET" && p == "/api/v1/inbox":
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		s.mu.Lock()
		out := []any{}
		for _, it := range s.Items {
			if toInt(it["id"]) > since && len(out) < limit {
				out = append(out, it)
			}
		}
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"items": out})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/inbox/") && strings.HasSuffix(p, "/ack"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/inbox/"), "/ack"), 10, 64)
		s.mu.Lock()
		kept := s.Items[:0]
		found := false
		for _, it := range s.Items {
			if toInt(it["id"]) == id {
				found = true
				continue
			}
			kept = append(kept, it)
		}
		s.Items = kept
		if found {
			s.Acked = append(s.Acked, id)
		}
		s.mu.Unlock()
		if !found {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "not found"}})
			return
		}
		w.WriteHeader(204)
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/rooms/") && strings.HasSuffix(p, "/assets"):
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		s.mu.Lock()
		id := fmt.Sprintf("a%d", len(s.assets)+1)
		as := map[string]any{"id": id, "filename": in["filename"], "content_type": in["content_type"], "size": in["size"], "status": "pending"}
		s.assets[id] = as
		s.mu.Unlock()
		writeJSON(w, 201, map[string]any{"asset": as, "upload": map[string]any{"method": "PUT", "url": s.URL + "/api/v1/assets/" + id + "/content"}})
	case r.Method == "PUT" && strings.HasPrefix(p, "/api/v1/assets/") && strings.HasSuffix(p, "/content"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/assets/"), "/content")
		s.mu.Lock()
		as := s.assets[id]
		s.mu.Unlock()
		if as == nil {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "not found"}})
			return
		}
		if r.Header.Get("Content-Type") != as["content_type"] {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "bad_request", "message": "Content-Type must be " + fmt.Sprint(as["content_type"])}})
			return
		}
		if int64(len(body)) != toInt(as["size"]) || r.ContentLength != toInt(as["size"]) {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "bad_request", "message": "size mismatch"}})
			return
		}
		as["status"] = "ready"
		writeJSON(w, 200, map[string]any{"asset": as})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/rooms/") && strings.HasSuffix(p, "/messages"):
		writeJSON(w, 201, map[string]any{"message": map[string]any{"id": "m-new", "room": "general", "seq": 7, "body": "x"}})
	case r.Method == "GET" && p == "/api/v1/tasks":
		writeJSON(w, 200, map[string]any{"tasks": []any{}})
	default:
		writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "no route " + r.Method + " " + p}})
	}
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	}
	return 0
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	since := r.URL.Query().Get("since")
	s.mu.Lock()
	s.Streams = append(s.Streams, since)
	first := len(s.Streams) == 1
	ch := make(chan []byte, 64)
	s.conns = append(s.conns, ch)
	cursor := s.cursor
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		for i, c := range s.conns {
			if c == ch {
				s.conns = append(s.conns[:i], s.conns[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := c.CloseRead(context.Background())
	if n, err := strconv.ParseInt(since, 10, 64); err == nil && n > 0 {
		cursor = n
	}
	hello, _ := json.Marshal(map[string]any{"type": "hello", "cursor": cursor, "member": "brennan", "key": "fizz"})
	if c.Write(ctx, websocket.MessageText, hello) != nil {
		return
	}
	if first && s.DropFirst {
		_ = c.Close(websocket.StatusGoingAway, "test drop")
		return
	}
	ping := time.NewTicker(50 * time.Millisecond)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-ch:
			if c.Write(ctx, websocket.MessageText, b) != nil {
				return
			}
		case <-ping.C:
			s.mu.Lock()
			pb, _ := json.Marshal(map[string]any{"type": "ping", "cursor": s.cursor})
			s.mu.Unlock()
			if c.Write(ctx, websocket.MessageText, pb) != nil {
				return
			}
		}
	}
}
