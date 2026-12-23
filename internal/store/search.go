package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Search (issue 0026) covers messages, thread replies, tasks (title, body
// and status note), standalone pinned notes, the names of files attached
// to live messages, and artifacts' titles and descriptions (0078). One
// query string carries words and operators:
//
//	from:@ana  in:#room  team:core  has:file  is:task  after:2026-11-01  before:2026-11-21
//
// Words match whole words and word beginnings ("deplo" finds "deploying");
// "quoted phrases", -exclusions and OR work as in a web search.

// Search result kinds.
const (
	KindMessage  = "message"
	KindReply    = "reply"
	KindTask     = "task"
	KindPin      = "pin"
	KindFile     = "file"
	KindArtifact = "artifact"
)

// SearchKinds are the kinds a search can return, in display order.
var SearchKinds = []string{KindMessage, KindReply, KindTask, KindPin, KindFile, KindArtifact}

// Snippets mark matched words with these two control characters; callers
// turn them into <mark> (web) or <b> (API) after escaping the text.
const (
	HitStart = "\x02"
	HitEnd   = "\x03"
)

// SearchQuery is a parsed search.
type SearchQuery struct {
	Text    string   // the words, operators removed
	Kinds   []string // empty: every kind
	From    string   // author handle, without @
	Room    string   // room slug or id
	Team    string   // team slug
	HasFile bool
	After   *time.Time // inclusive
	Before  *time.Time // exclusive
	Order   string     // "relevance" or "newest"; "" picks relevance when there are words
}

// ErrBadSearch is a search that cannot be run as written; its text says why.
type ErrBadSearch struct{ Msg string }

func (e ErrBadSearch) Error() string { return e.Msg }

// Empty reports whether the query asks for nothing at all.
func (q SearchQuery) Empty() bool {
	return strings.TrimSpace(q.Text) == "" && len(q.Kinds) == 0 && q.From == "" && q.Room == "" && q.Team == "" &&
		!q.HasFile && q.After == nil && q.Before == nil
}

// A search's text is bounded: each word is matched and ranked on its own,
// so a very long one costs the database seconds (0222).
const (
	MaxSearchText  = 500
	MaxSearchWords = 32
)

func notWordRune(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// ParseSearch splits a query string into words and operators. Unknown
// operators ("http://…", "note:") stay words.
func ParseSearch(s string) (SearchQuery, error) {
	var q SearchQuery
	if utf8.RuneCountInString(s) > MaxSearchText {
		return q, ErrBadSearch{fmt.Sprintf("a search is at most %d characters", MaxSearchText)}
	}
	var words []string
	for _, tok := range searchTokens(s) {
		if strings.HasPrefix(tok, `"`) {
			words = append(words, tok)
			continue
		}
		key, val, ok := strings.Cut(tok, ":")
		if !ok || val == "" {
			words = append(words, tok)
			continue
		}
		// in:"a value" (the search box quotes a value with spaces, 0070).
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
		}
		var err error
		switch strings.ToLower(key) {
		case "from":
			q.From = strings.TrimPrefix(val, "@")
		case "in":
			q.Room = strings.TrimPrefix(val, "#")
		case "team":
			q.Team = val
		case "has":
			if !strings.EqualFold(val, "file") && !strings.EqualFold(val, "files") {
				return q, ErrBadSearch{fmt.Sprintf("has:%s is not a filter; use has:file", val)}
			}
			q.HasFile = true
		case "is":
			err = q.AddKind(val)
		case "after":
			q.After, err = SearchDate(val, false)
		case "before":
			q.Before, err = SearchDate(val, false)
		case "on":
			if q.After, err = SearchDate(val, false); err == nil {
				q.Before, err = SearchDate(val, true)
			}
		case "order", "sort":
			err = q.SetOrder(val)
		default:
			words = append(words, tok)
		}
		if err != nil {
			return q, err
		}
	}
	q.Text = strings.Join(words, " ")
	if n := len(strings.FieldsFunc(q.Text, notWordRune)); n > MaxSearchWords {
		return q, ErrBadSearch{fmt.Sprintf("a search is at most %d words", MaxSearchWords)}
	}
	return q, nil
}

// AddKind adds a kind filter; plurals and "thread" (a reply) are accepted.
func (q *SearchQuery) AddKind(k string) error {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "messages":
		k = KindMessage
	case "replies", "thread", "threads":
		k = KindReply
	case "tasks":
		k = KindTask
	case "pins", "pinned", "note", "notes":
		k = KindPin
	case "files":
		k = KindFile
	case "artifacts":
		k = KindArtifact
	}
	for _, known := range SearchKinds {
		if k == known {
			for _, have := range q.Kinds {
				if have == k {
					return nil
				}
			}
			q.Kinds = append(q.Kinds, k)
			return nil
		}
	}
	return ErrBadSearch{fmt.Sprintf("is:%s is not a kind; use message, reply, task, pin, file or artifact", k)}
}

// SetOrder sets the order: relevance or newest.
func (q *SearchQuery) SetOrder(o string) error {
	switch strings.ToLower(o) {
	case "", "relevance", "relevant", "best":
		q.Order = "relevance"
	case "newest", "new", "recent", "latest", "date":
		q.Order = "newest"
	default:
		return ErrBadSearch{fmt.Sprintf("order %q is not known; use relevance or newest", o)}
	}
	return nil
}

// SearchDate reads YYYY-MM-DD (UTC) or an RFC 3339 time; with next, the
// start of the following day (for an inclusive "before" a date).
func SearchDate(s string, next bool) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil, ErrBadSearch{fmt.Sprintf("%q is not a date; write it as YYYY-MM-DD", s)}
	}
	if next {
		t = t.AddDate(0, 0, 1)
	}
	return &t, nil
}

// SearchTokens splits a query as ParseSearch does: on spaces, keeping
// "quoted phrases" and op:"quoted values" whole.
func SearchTokens(s string) []string { return searchTokens(s) }

// searchTokens splits on spaces, keeping "quoted phrases" (and -"phrases")
// as one token with their quotes.
func searchTokens(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			cur.WriteRune(r)
			if inQuote {
				inQuote = false
				flush()
			} else {
				inQuote = true
			}
		case unicode.IsSpace(r) && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	if inQuote {
		cur.WriteRune('"')
	}
	flush()
	return out
}

// TSQuery turns a query's words into a to_tsquery expression: every word
// is a prefix (word:*), a quoted phrase or a word with punctuation inside
// ("0026.md") is a sequence (a <-> b), -word excludes and OR joins its
// neighbours. Only letters and digits reach the expression, so it is always
// valid. "" means the words held nothing searchable.
func TSQuery(text string) string {
	var parts []string
	or := false
	for _, tok := range searchTokens(text) {
		quoted := strings.HasPrefix(tok, `"`) || strings.HasPrefix(tok, `-"`)
		if !quoted && strings.EqualFold(tok, "or") {
			or = len(parts) > 0
			continue
		}
		neg := false
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			neg, tok = true, tok[1:]
		}
		words := strings.FieldsFunc(tok, notWordRune)
		if len(words) == 0 {
			continue
		}
		for i, w := range words {
			words[i] = strings.ToLower(w) + ":*"
		}
		op := words[0]
		if len(words) > 1 {
			op = "(" + strings.Join(words, " <-> ") + ")"
		}
		if neg {
			op = "!" + op
		}
		if or && !neg {
			parts[len(parts)-1] = "(" + parts[len(parts)-1] + " | " + op + ")"
		} else {
			parts = append(parts, op)
		}
		or = false
	}
	return strings.Join(parts, " & ")
}

// tsQueryExpr is TSQuery as SQL (a tsquery value), with each word a prefix
// of either its English stem or the word itself. A prefix can't go
// through the English stemmer alone: "capy" stems to "capi", which
// "capybara" doesn't start with, while "migration" must still find
// "migrations" (stored as "migrat"). Phrases are matched by their English
// stems, as to_tsquery does. A stop word on its own adds nothing,
// as with to_tsquery('english', ...). arg adds a query parameter. "" when
// TSQuery is "".
func tsQueryExpr(text string, arg func(any) string) string {
	term := func(w string) string {
		a := arg(strings.ToLower(w)+":*") + `::text`
		en := `to_tsquery('english', ` + a + `)`
		return `(CASE WHEN numnode(` + en + `) = 0 THEN ` + en + ` ELSE ` + en + ` || to_tsquery('simple', ` + a + `) END)`
	}
	var parts []string
	or := false
	for _, tok := range searchTokens(text) {
		quoted := strings.HasPrefix(tok, `"`) || strings.HasPrefix(tok, `-"`)
		if !quoted && strings.EqualFold(tok, "or") {
			or = len(parts) > 0
			continue
		}
		neg := false
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			neg, tok = true, tok[1:]
		}
		words := strings.FieldsFunc(tok, notWordRune)
		if len(words) == 0 {
			continue
		}
		var op string
		if len(words) == 1 {
			op = term(words[0])
		} else {
			// A phrase goes through the English parser whole, so a stop
			// word inside it keeps its place ("pipeline is flaky").
			for i, w := range words {
				words[i] = strings.ToLower(w) + ":*"
			}
			op = `to_tsquery('english', ` + arg(strings.Join(words, " <-> ")) + `::text)`
		}
		if neg {
			op = `(!! ` + op + `)`
		}
		if or && !neg {
			parts[len(parts)-1] = "(" + parts[len(parts)-1] + " || " + op + ")"
		} else {
			parts = append(parts, op)
		}
		or = false
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, " && ") + ")"
}

// SearchScope is what the caller may see: rooms whose messages, pins and
// files they may read, and teams whose tasks they may read.
type SearchScope struct {
	RoomIDs []string
	TeamIDs []string
	// ArtifactMember and ArtifactPerson find artifacts (0078): those
	// ArtifactPerson owns, and those granted to ArtifactMember, its rooms
	// and its teams, as api.ArtifactAccessFor decides. "" searches none.
	ArtifactMember, ArtifactPerson string
}

// SearchResult is one match.
type SearchResult struct {
	Kind string `json:"kind"`
	ID   string `json:"id"` // the message's, task's, pin's or file's id
	// RoomID and Room: where it is. An artifact's is a room it is shared
	// with that the caller is in, or "".
	RoomID string  `json:"room_id"`
	Room   string  `json:"room"`
	Team   *string `json:"team"`
	// MessageID is the message to open: the message itself, a task's
	// announcement, the message a file is attached to. Nil for a note.
	MessageID *string   `json:"message_id"`
	ThreadID  *string   `json:"thread_id"` // set when MessageID is a reply
	Seq       int64     `json:"seq"`
	Author    Author    `json:"author"`
	Title     string    `json:"title,omitempty"`  // a task's title, a file's name
	Status    string    `json:"status,omitempty"` // a task's status
	Pinned    bool      `json:"pinned"`           // a pinned message, or a note
	Snippet   string    `json:"snippet"`
	CreatedAt time.Time `json:"created_at"`
	// Files only.
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// SearchRoomCount is how many matches one room has.
type SearchRoomCount struct {
	RoomID string `json:"room_id"`
	Room   string `json:"room"`
	Count  int    `json:"count"`
}

// SearchPage is a page of results.
type SearchPage struct {
	Results []SearchResult `json:"results"`
	// Next is the cursor of the following page; "" on the last.
	Next string `json:"next_cursor"`
	// Order is the order used: relevance or newest.
	Order string `json:"order"`
	// Rooms counts every match per room, ignoring the room filter, when
	// asked for (SearchOptions.Counts).
	Rooms []SearchRoomCount `json:"rooms,omitempty"`
}

// SearchOptions page a search.
type SearchOptions struct {
	Cursor string
	Limit  int
	Counts bool
}

// MaxSearchLimit bounds a page.
const MaxSearchLimit = 100

// ErrBadCursor: the cursor did not come from a search.
var ErrBadCursor = ErrBadSearch{"cursor is not valid; start again without it"}

func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o" + strconv.Itoa(offset)))
}

func decodeCursor(c string) (int, error) {
	if c == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(b) < 2 || b[0] != 'o' {
		return 0, ErrBadCursor
	}
	n, err := strconv.Atoi(string(b[1:]))
	if err != nil || n < 0 || n > 10000 {
		return 0, ErrBadCursor
	}
	return n, nil
}

// searchSQL builds the union of every kind the query asks for. Its columns:
// kind, id, room_id, room, team, message_id, thread_id, seq, author (5),
// title, status, pinned, doc, cfg, rank, created_at, content_type, size.
// doc is the text the snippet is cut from and cfg its text search config.
type searchSQL struct {
	args []any
}

func (b *searchSQL) arg(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}

func (s *Store) searchUnion(b *searchSQL, sc SearchScope, q SearchQuery, tsq string, withRoom bool) string {
	want := map[string]bool{}
	for _, k := range q.Kinds {
		want[k] = true
	}
	all := len(want) == 0
	var roomsArg, teamsArg string
	rooms := func() string {
		if roomsArg == "" {
			roomsArg = b.arg(sc.RoomIDs)
		}
		return roomsArg
	}
	teams := func() string {
		if teamsArg == "" {
			teamsArg = b.arg(sc.TeamIDs)
		}
		return teamsArg
	}
	var text string
	if tsq != "" {
		text = tsQueryExpr(q.Text, b.arg)
	}
	var from, room, team, after, before string
	if q.From != "" {
		from = b.arg(strings.ToLower(q.From))
	}
	if withRoom && q.Room != "" {
		room = b.arg(q.Room)
	}
	if q.Team != "" {
		team = b.arg(q.Team)
	}
	if q.After != nil {
		after = b.arg(*q.After)
	}
	if q.Before != nil {
		before = b.arg(*q.Before)
	}
	author := `a.id AS a_id, a.handle AS a_handle, a.name AS a_name, ` + avatarExpr("a") + ` AS a_avatar, a.kind AS a_kind`
	common := func(alias, created string) string {
		var w []string
		if from != "" {
			w = append(w, `lower(a.handle) = `+from)
		}
		if room != "" {
			w = append(w, `(r.slug = `+room+` OR r.id::text = `+room+`)`)
		}
		if team != "" {
			w = append(w, `tm.slug = `+team)
		}
		if after != "" {
			w = append(w, alias+`.`+created+` >= `+after)
		}
		if before != "" {
			w = append(w, alias+`.`+created+` < `+before)
		}
		if len(w) == 0 {
			return ""
		}
		return " AND " + strings.Join(w, " AND ")
	}
	rank := func(col, cfg string) string {
		if text == "" {
			return `0::real`
		}
		return `ts_rank(` + col + `, ` + text + `)`
	}
	match := func(col, cfg string) string {
		if text == "" {
			return ""
		}
		return ` AND ` + col + ` @@ ` + text
	}

	var branches []string
	// Messages and replies. A task's announcement is found as the task.
	if all || want[KindMessage] || want[KindReply] || want[KindPin] {
		var kinds []string
		if !all {
			if want[KindMessage] {
				kinds = append(kinds, `m.thread_id IS NULL`)
			}
			if want[KindReply] {
				kinds = append(kinds, `m.thread_id IS NOT NULL`)
			}
			if want[KindPin] {
				kinds = append(kinds, `EXISTS (SELECT 1 FROM pins p WHERE p.room_id = m.room_id AND p.message_id = m.id)`)
			}
		}
		w := ``
		if len(kinds) > 0 {
			w = ` AND (` + strings.Join(kinds, " OR ") + `)`
		}
		if q.HasFile {
			w += ` AND EXISTS (SELECT 1 FROM message_assets x WHERE x.message_id = m.id)`
		}
		branches = append(branches, `SELECT CASE WHEN m.thread_id IS NULL THEN 'message' ELSE 'reply' END AS kind, m.id, m.room_id, r.slug AS room, tm.slug AS team,
	m.id AS message_id, m.thread_id, m.seq, `+author+`, ''::text AS title, ''::text AS status,
	EXISTS (SELECT 1 FROM pins p WHERE p.room_id = m.room_id AND p.message_id = m.id) AS pinned,
	m.body AS doc, 'english' AS cfg, `+rank("m.search", "english")+` AS rank, m.created_at, ''::text AS content_type, 0::bigint AS size
	FROM messages m JOIN rooms r ON r.id = m.room_id JOIN members a ON a.id = m.author_id LEFT JOIN teams tm ON tm.id = r.team_id
	WHERE m.room_id = ANY(`+rooms()+`::uuid[]) AND r.status = 'active' AND m.deleted_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.message_id = m.id)`+match("m.search", "english")+w+common("m", "created_at"))
	}
	// Tasks: those of the caller's teams, wherever they were announced.
	if (all || want[KindTask]) && !q.HasFile {
		branches = append(branches, `SELECT 'task' AS kind, t.id, t.room_id, r.slug AS room, tm.slug AS team, t.message_id, NULL::uuid AS thread_id, tmsg.seq, `+author+`,
	t.title, t.status, false AS pinned,
	CASE WHEN t.body = '' AND t.status_note = '' THEN t.title ELSE concat_ws(' · ', NULLIF(t.body, ''), NULLIF(t.status_note, '')) END AS doc,
	'english' AS cfg, `+rank("t.search", "english")+` AS rank, t.created_at, ''::text AS content_type, 0::bigint AS size
	FROM tasks t JOIN rooms r ON r.id = t.room_id JOIN teams tm ON tm.id = t.team_id JOIN members a ON a.id = t.created_by
	JOIN messages tmsg ON tmsg.id = t.message_id
	WHERE t.team_id = ANY(`+teams()+`::uuid[]) AND r.status = 'active' AND tmsg.deleted_at IS NULL`+match("t.search", "english")+common("t", "created_at"))
	}
	// Standalone notes. Pinned messages come with the messages.
	if (all || want[KindPin]) && !q.HasFile {
		branches = append(branches, `SELECT 'pin' AS kind, p.id, p.room_id, r.slug AS room, tm.slug AS team, NULL::uuid AS message_id, NULL::uuid AS thread_id, 0::bigint AS seq, `+author+`,
	''::text AS title, ''::text AS status, true AS pinned,
	p.body AS doc, 'english' AS cfg, `+rank("p.search", "english")+` AS rank, p.created_at, ''::text AS content_type, 0::bigint AS size
	FROM pins p JOIN rooms r ON r.id = p.room_id JOIN members a ON a.id = p.created_by LEFT JOIN teams tm ON tm.id = r.team_id
	WHERE p.message_id IS NULL AND p.room_id = ANY(`+rooms()+`::uuid[]) AND r.status = 'active'`+match("p.search", "english")+common("p", "created_at"))
	}
	// Files attached to a live message (a deleted message's files are gone
	// from it).
	if all || want[KindFile] {
		branches = append(branches, `SELECT 'file' AS kind, s.id, s.room_id, r.slug AS room, tm.slug AS team, fm.id AS message_id, fm.thread_id, fm.seq, `+author+`,
	s.filename AS title, ''::text AS status, false AS pinned,
	s.filename AS doc, 'simple' AS cfg, `+rank("s.search", "simple")+` AS rank, s.created_at, s.content_type, s.size
	FROM assets s JOIN rooms r ON r.id = s.room_id JOIN members a ON a.id = s.uploader_id LEFT JOIN teams tm ON tm.id = r.team_id
	JOIN LATERAL (SELECT fmm.id, fmm.thread_id, fmm.seq FROM message_assets x JOIN messages fmm ON fmm.id = x.message_id
		WHERE x.asset_id = s.id AND fmm.deleted_at IS NULL ORDER BY fmm.created_at LIMIT 1) fm ON true
	WHERE s.room_id = ANY(`+rooms()+`::uuid[]) AND s.status = 'ready' AND r.status = 'active'`+match("s.search", "simple")+common("s", "created_at"))
	}
	// Artifacts the caller may see (0078). in: and team: keep those shared
	// with that room, or that team or one of its rooms; the room shown is
	// one it is shared with that the caller is in. from: is who made it;
	// dates are when it was last updated.
	if (all || want[KindArtifact]) && !q.HasFile && sc.ArtifactMember != "" {
		member, person := b.arg(sc.ArtifactMember)+"::uuid", b.arg(sc.ArtifactPerson)+"::uuid"
		var w []string
		if from != "" {
			w = append(w, `lower(a.handle) = `+from)
		}
		inRoom := ""
		if room != "" {
			inRoom = ` AND (r.slug = ` + room + ` OR r.id::text = ` + room + `)`
			w = append(w, `ar.id IS NOT NULL`)
		}
		if team != "" {
			w = append(w, artifactInTeam(member, team))
		}
		if after != "" {
			w = append(w, `x.updated_at >= `+after)
		}
		if before != "" {
			w = append(w, `x.updated_at < `+before)
		}
		cond := ""
		if len(w) > 0 {
			cond = " AND " + strings.Join(w, " AND ")
		}
		branches = append(branches, `SELECT 'artifact' AS kind, x.id, ar.id AS room_id, ar.slug AS room, ar.team, NULL::uuid AS message_id, NULL::uuid AS thread_id, 0::bigint AS seq, `+author+`,
	x.title, ''::text AS status, false AS pinned,
	CASE WHEN x.description = '' THEN x.title ELSE x.description END AS doc, 'english' AS cfg, `+rank("x.search", "english")+` AS rank, x.updated_at AS created_at, ''::text AS content_type, 0::bigint AS size
	FROM artifacts x JOIN members a ON a.id = x.created_by
	LEFT JOIN LATERAL (SELECT r.id, r.slug, rt.slug AS team FROM artifact_grants g JOIN rooms r ON r.id = g.room_id AND r.status = 'active'
		LEFT JOIN teams rt ON rt.id = r.team_id
		WHERE g.artifact_id = x.id AND r.id = ANY(`+rooms()+`::uuid[])`+inRoom+` ORDER BY g.created_at, r.slug LIMIT 1) ar ON true
	WHERE x.status = 'active' AND (`+artifactRoleExpr(member, person)+`) IS NOT NULL`+match("x.search", "english")+cond)
	}
	if len(branches) == 0 {
		return ""
	}
	return strings.Join(branches, "\nUNION ALL\n")
}

// Search runs q over what sc lets the caller see.
func (s *Store) Search(ctx context.Context, sc SearchScope, q SearchQuery, o SearchOptions) (SearchPage, error) {
	page := SearchPage{Results: []SearchResult{}}
	if o.Limit <= 0 || o.Limit > MaxSearchLimit {
		o.Limit = 25
	}
	offset, err := decodeCursor(o.Cursor)
	if err != nil {
		return page, err
	}
	tsq := TSQuery(q.Text)
	if q.Order == "" {
		q.Order = "newest"
		if tsq != "" {
			q.Order = "relevance"
		}
	}
	page.Order = q.Order
	if strings.TrimSpace(q.Text) != "" && tsq == "" {
		// Only punctuation: nothing can match.
		return page, nil
	}
	if q.Empty() {
		return page, ErrBadSearch{"search for some words, or use a filter such as from:@handle"}
	}
	if len(sc.RoomIDs) == 0 && len(sc.TeamIDs) == 0 && sc.ArtifactMember == "" {
		return page, nil
	}
	order := `created_at DESC, id`
	if q.Order == "relevance" {
		order = `rank DESC, created_at DESC, id`
	}

	b := &searchSQL{}
	union := s.searchUnion(b, sc, q, tsq, true)
	if union == "" {
		return page, nil
	}
	lim, off := b.arg(o.Limit+1), b.arg(offset)
	// ts_headline's parser reads "<...>" as an HTML tag and drops it (and
	// can swallow up to the next ">"), so "<" goes in as \x01 and comes back.
	snippet := `left(doc, 280)`
	if tsq != "" {
		snippet = `ts_headline(cfg::regconfig, replace(doc, '<', chr(1)), ` + tsQueryExpr(q.Text, b.arg) + `, 'StartSel=' || chr(2) || ', StopSel=' || chr(3) || ', MaxWords=32, MinWords=12')`
	}
	sql := `SELECT kind, id, COALESCE(room_id::text, ''), COALESCE(room, ''), team, message_id, thread_id, seq, a_id, a_handle, a_name, a_avatar, a_kind, title, status, pinned,
	` + snippet + `,
	created_at, content_type, size
	FROM (SELECT * FROM (` + union + `) u ORDER BY ` + order + ` LIMIT ` + lim + ` OFFSET ` + off + `) pg
	ORDER BY ` + order
	rows, err := s.Pool.Query(ctx, sql, b.args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var r SearchResult
		if err := rows.Scan(&r.Kind, &r.ID, &r.RoomID, &r.Room, &r.Team, &r.MessageID, &r.ThreadID, &r.Seq,
			&r.Author.ID, &r.Author.Handle, &r.Author.Name, &r.Author.Avatar, &r.Author.Kind,
			&r.Title, &r.Status, &r.Pinned, &r.Snippet, &r.CreatedAt, &r.ContentType, &r.Size); err != nil {
			return page, err
		}
		r.Snippet = strings.ReplaceAll(r.Snippet, "\x01", "<")
		page.Results = append(page.Results, r)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Results) > o.Limit {
		page.Results = page.Results[:o.Limit]
		page.Next = encodeCursor(offset + o.Limit)
	}
	if o.Counts {
		if page.Rooms, err = s.searchCounts(ctx, sc, q, tsq); err != nil {
			return page, err
		}
	}
	return page, nil
}

// searchCounts counts matches per room, whatever the room filter.
func (s *Store) searchCounts(ctx context.Context, sc SearchScope, q SearchQuery, tsq string) ([]SearchRoomCount, error) {
	b := &searchSQL{}
	union := s.searchUnion(b, sc, q, tsq, false)
	if union == "" {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT room_id, room, count(*) FROM (`+union+`) u WHERE room_id IS NOT NULL
		GROUP BY room_id, room ORDER BY count(*) DESC, room LIMIT 50`, b.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SearchRoomCount, error) {
		var c SearchRoomCount
		err := r.Scan(&c.RoomID, &c.Room, &c.Count)
		return c, err
	})
}

// SearchRoomIDs are the rooms memberID may search: every room they are in
// that is active: not pending deletion (0032) or being deleted; retired
// rooms (0024) are included.
func (s *Store) SearchRoomIDs(ctx context.Context, memberID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id FROM rooms r JOIN room_members rm ON rm.room_id = r.id
		WHERE rm.member_id = $1 AND r.status = 'active'`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SearchPeople lists the active people and agents who share an active room
// with memberID, and memberID, by name: the search box's from: and @
// suggestions (0070).
func (s *Store) SearchPeople(ctx context.Context, memberID string) ([]Member, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+memberColsFor("m")+`, true FROM members m
		WHERE m.status = 'active' AND (m.id = $1 OR EXISTS (
			SELECT 1 FROM room_members a JOIN room_members b ON b.room_id = a.room_id JOIN rooms r ON r.id = a.room_id
			WHERE a.member_id = $1 AND b.member_id = m.id AND r.status = 'active'))
		ORDER BY lower(m.name), m.handle`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) { return scanMember(r) })
}

// IsBadSearch reports whether err is the caller's mistake.
func IsBadSearch(err error) bool {
	var e ErrBadSearch
	return errors.As(err, &e)
}
