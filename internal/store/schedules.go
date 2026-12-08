package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Schedules (0126): an agent runs in a room at set local times with a
// fixed prompt. The clock is on the owner's runners: each installs the
// schedules as native OS jobs (launchd, systemd) that fire through
// FireSchedule when a slot comes. The server decides: the first eligible
// fire for a slot queues a run with reason "schedule" and no trigger
// message, bound to the runner that fired it; every other fire is told
// not to run.

// ScheduleLabel is the via label of the messages a scheduled run posts:
// "scheduled · <name>".
const ScheduleLabel = "scheduled"

// ScheduleSlack is how far from a slot a fire may come and still count as
// that slot's: clocks a little off, a job started late. A fire further
// from any slot (a Mac waking hours later, a job installed from times
// since changed) is refused: no catch-up (0126).
const ScheduleSlack = 3 * time.Minute

// turnedAwayPrefix marks a fire a runner made that was turned away (pinned
// elsewhere, runtime not reported): kept to explain a missed slot.
const turnedAwayPrefix = "turned away: "

// MaxSchedulesPerAgent bounds an agent's schedules.
const MaxSchedulesPerAgent = 20

// AllDays is the days mask for every day of the week.
const AllDays = 127

// Schedule is one of an agent's schedules.
type Schedule struct {
	ID          string    `json:"id"`
	AgentID     string    `json:"agent_id"`
	Agent       string    `json:"agent"`
	RoomID      string    `json:"room_id"`
	Room        string    `json:"room"`
	Name        string    `json:"name"`
	Prompt      string    `json:"prompt"`
	Times       []string  `json:"times"`
	Days        string    `json:"days"`
	TZ          string    `json:"tz"`
	Enabled     bool      `json:"enabled"`
	ActiveSince time.Time `json:"active_since"`
	CreatedBy   string    `json:"created_by,omitempty"`
	// Restricted (0162): made by the agent after it read a connected
	// server's content; its runs start with that run's limits (0138).
	Restricted bool      `json:"restricted,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// NextAt is the next slot (nil while paused). LastFire is the latest
	// fire, with its run's outcome.
	NextAt   *time.Time    `json:"next_at"`
	LastFire *ScheduleFire `json:"last_fire"`

	daysMask int
}

// ScheduleFire is one slot of a schedule: fired (with its run's outcome),
// failed on the runner, or missed (no runner fired it).
type ScheduleFire struct {
	ID     string    `json:"id,omitempty"`
	SlotAt time.Time `json:"slot_at"`
	// Status: queued, running, success (the agent replied), no_reply,
	// failed, cancelled (the run's), error (the runner could not fire it),
	// refused (the agent could not run there), or missed.
	Status         string     `json:"status"`
	Error          string     `json:"error,omitempty"`
	Runner         string     `json:"runner,omitempty"`
	RunID          *string    `json:"run_id,omitempty"`
	ReplyMessageID *string    `json:"reply_message_id,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	CostUSD        *float64   `json:"cost_usd,omitempty"`
	FiredAt        *time.Time `json:"fired_at,omitempty"`
}

const scheduleCols = `s.id, s.agent_id, m.handle, s.room_id, r.slug, s.name, s.prompt, s.times, s.days, s.tz, s.enabled,
	s.active_since, COALESCE(c.handle, ''), s.created_at, s.updated_at, s.restricted`

const scheduleFrom = ` FROM agent_schedules s JOIN members m ON m.id = s.agent_id JOIN rooms r ON r.id = s.room_id
	LEFT JOIN members c ON c.id = s.created_by`

func scanSchedule(row pgx.Row) (Schedule, error) {
	var x Schedule
	err := row.Scan(&x.ID, &x.AgentID, &x.Agent, &x.RoomID, &x.Room, &x.Name, &x.Prompt, &x.Times, &x.daysMask, &x.TZ, &x.Enabled,
		&x.ActiveSince, &x.CreatedBy, &x.CreatedAt, &x.UpdatedAt, &x.Restricted)
	x.Days = FormatDays(x.daysMask)
	return x, notFound(err)
}

// next fills NextAt as of now.
func (x *Schedule) next(now time.Time) {
	x.NextAt = nil
	if !x.Enabled {
		return
	}
	if loc, err := time.LoadLocation(x.TZ); err == nil {
		if t, ok := NextDue(x.Times, x.daysMask, loc, now); ok {
			x.NextAt = &t
		}
	}
}

// ScheduleInput is a new schedule, or (with nil fields left alone) a
// change to one.
type ScheduleInput struct {
	Name, Prompt *string
	Times        []string
	Days         *string
	TZ           *string
	Enabled      *bool
	// Restricted true marks the schedule restricted (0162); false clears
	// it (the owner only: the API checks).
	Restricted *bool
}

// ScheduleError is a schedule the caller must fix: the message says how.
type ScheduleError struct{ Msg string }

func (e *ScheduleError) Error() string { return e.Msg }

func schedErr(format string, a ...any) error { return &ScheduleError{Msg: fmt.Sprintf(format, a...)} }

// ParseTimes checks and normalizes local times ("7:15" → "07:15"),
// sorted, without repeats.
func ParseTimes(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, schedErr("give at least one time, like 07:15")
	}
	var out []string
	for _, s := range in {
		for _, f := range strings.Split(s, ",") {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			h, m, ok := strings.Cut(f, ":")
			hh, err1 := strconv.Atoi(h)
			mm, err2 := strconv.Atoi(m)
			if !ok || err1 != nil || err2 != nil || len(m) != 2 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
				return nil, schedErr("%q is not a time: use 24-hour HH:MM, like 07:15 or 15:30", f)
			}
			t := fmt.Sprintf("%02d:%02d", hh, mm)
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	if len(out) == 0 {
		return nil, schedErr("give at least one time, like 07:15")
	}
	if len(out) > 24 {
		return nil, schedErr("a schedule has at most 24 times a day")
	}
	slices.Sort(out)
	return out, nil
}

var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// ParseDays reads days as "daily", "weekdays", "weekends", or a list of
// days and ranges ("mon-fri", "mon,wed,fri", "sat-sun") into a mask, bit
// 0 Sunday.
func ParseDays(s string) (int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "daily", "every day", "all", "*":
		return AllDays, nil
	case "weekdays":
		return 0b0111110, nil
	case "weekends":
		return 0b1000001, nil
	}
	day := func(d string) (int, error) {
		d = strings.TrimSpace(d)
		for i, n := range dayNames {
			if len(d) >= 3 && strings.HasPrefix(n, d[:3]) && strings.HasPrefix(dayFull[i], d) {
				return i, nil
			}
		}
		return 0, schedErr("%q is not a day: use mon, tue, wed, thu, fri, sat, sun, a range like mon-fri, or daily, weekdays, weekends", d)
	}
	mask := 0
	for _, part := range strings.Split(s, ",") {
		a, b, isRange := strings.Cut(part, "-")
		from, err := day(a)
		if err != nil {
			return 0, err
		}
		to := from
		if isRange {
			if to, err = day(b); err != nil {
				return 0, err
			}
		}
		for i := from; ; i = (i + 1) % 7 {
			mask |= 1 << i
			if i == to {
				break
			}
		}
	}
	return mask, nil
}

var dayFull = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

// FormatDays writes a days mask as ParseDays reads it: "daily",
// "weekdays", "weekends", or ranges and days from Monday ("mon-wed,fri").
func FormatDays(mask int) string {
	switch mask {
	case AllDays:
		return "daily"
	case 0b0111110:
		return "weekdays"
	case 0b1000001:
		return "weekends"
	}
	// Monday first, Sunday last.
	order := []int{1, 2, 3, 4, 5, 6, 0}
	var parts []string
	for i := 0; i < len(order); {
		if mask&(1<<order[i]) == 0 {
			i++
			continue
		}
		j := i
		for j+1 < len(order) && mask&(1<<order[j+1]) != 0 {
			j++
		}
		switch {
		case j == i:
			parts = append(parts, dayNames[order[i]])
		case j == i+1:
			parts = append(parts, dayNames[order[i]], dayNames[order[j]])
		default:
			parts = append(parts, dayNames[order[i]]+"-"+dayNames[order[j]])
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// LoadZone checks a time zone name.
func LoadZone(tz string) (*time.Location, error) {
	if tz == "" || tz == "Local" {
		return nil, schedErr("give a time zone, like America/Los_Angeles")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, schedErr("%q is not a time zone: use a name like America/Los_Angeles or UTC", tz)
	}
	return loc, nil
}

// NextDue is the first slot strictly after after: one of times (sorted
// "HH:MM") on a day in days, as a wall-clock time in loc. A local time
// that a DST change skips falls an hour later, as time.Date has it.
func NextDue(times []string, days int, loc *time.Location, after time.Time) (time.Time, bool) {
	if days&AllDays == 0 || len(times) == 0 {
		return time.Time{}, false
	}
	local := after.In(loc)
	y, mo, d := local.Date()
	for i := 0; i < 8; i++ {
		day := time.Date(y, mo, d+i, 12, 0, 0, 0, loc)
		if days&(1<<int(day.Weekday())) == 0 {
			continue
		}
		for _, t := range times {
			hh, _ := strconv.Atoi(t[:2])
			mm, _ := strconv.Atoi(t[3:])
			at := time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, loc)
			if at.After(after) {
				return at, true
			}
		}
	}
	return time.Time{}, false
}

// PrevDue is the latest slot at or before at, or false when there is none
// in the week before it.
func PrevDue(times []string, days int, loc *time.Location, at time.Time) (time.Time, bool) {
	if days&AllDays == 0 || len(times) == 0 {
		return time.Time{}, false
	}
	local := at.In(loc)
	y, mo, d := local.Date()
	for i := 0; i < 8; i++ {
		day := time.Date(y, mo, d-i, 12, 0, 0, 0, loc)
		if days&(1<<int(day.Weekday())) == 0 {
			continue
		}
		for j := len(times) - 1; j >= 0; j-- {
			hh, _ := strconv.Atoi(times[j][:2])
			mm, _ := strconv.Atoi(times[j][3:])
			t := time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, loc)
			if !t.After(at) {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// SlotNear is the slot a fire at now belongs to: the nearest within
// ScheduleSlack either side, or false.
func SlotNear(times []string, days int, loc *time.Location, now time.Time) (time.Time, bool) {
	var best time.Time
	found := false
	consider := func(t time.Time, ok bool) {
		if !ok {
			return
		}
		d := now.Sub(t).Abs()
		if d <= ScheduleSlack && (!found || d < now.Sub(best).Abs()) {
			best, found = t, true
		}
	}
	consider(PrevDue(times, days, loc, now))
	consider(NextDue(times, days, loc, now))
	return best, found
}

// scheduleRoom checks that agentID can run in room ref and returns its id.
func (s *Store) scheduleRoom(ctx context.Context, q querier, ref, agentID string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT r.id FROM rooms r JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2
		WHERE r.status = 'active' AND r.retired_at IS NULL AND (r.slug = $1 OR r.id::text = $1)`, ref, agentID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", schedErr("the agent is not in an active room %q: add it to the room first", ref)
	}
	return id, err
}

// CreateSchedule adds a schedule for agentID in room ref, made by byID.
func (s *Store) CreateSchedule(ctx context.Context, agentID, roomRef, byID string, in ScheduleInput, now time.Time) (Schedule, error) {
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		return Schedule{}, schedErr("give the schedule a name, like \"Morning report\"")
	}
	if in.Prompt == nil || strings.TrimSpace(*in.Prompt) == "" {
		return Schedule{}, schedErr("give the schedule a prompt: what the agent should do each time")
	}
	if in.TZ == nil {
		return Schedule{}, schedErr("give a time zone, like America/Los_Angeles")
	}
	v, err := checkSchedule(*in.Name, *in.Prompt, in.Times, in.Days, *in.TZ)
	if err != nil {
		return Schedule{}, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	restricted := in.Restricted != nil && *in.Restricted
	var id string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_schedules WHERE agent_id = $1`, agentID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxSchedulesPerAgent {
			return schedErr("an agent has at most %d schedules; remove one first", MaxSchedulesPerAgent)
		}
		roomID, err := s.scheduleRoom(ctx, tx, roomRef, agentID)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO agent_schedules (agent_id, room_id, name, prompt, times, days, tz, enabled, active_since, created_by, restricted)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10,'')::uuid, $11) RETURNING id`,
			agentID, roomID, v.name, v.prompt, v.times, v.days, v.tz, enabled, now, byID, restricted).Scan(&id)
	})
	if err != nil {
		return Schedule{}, err
	}
	return s.ScheduleByID(ctx, id, now)
}

type scheduleValues struct {
	name, prompt, tz string
	times            []string
	days             int
	loc              *time.Location
}

func checkSchedule(name, prompt string, times []string, days *string, tz string) (scheduleValues, error) {
	v := scheduleValues{name: strings.TrimSpace(name), prompt: strings.TrimSpace(prompt), tz: tz, days: AllDays}
	if n := len([]rune(v.name)); n < 1 || n > 80 {
		return v, schedErr("a schedule's name is 1 to 80 characters")
	}
	if n := len([]rune(v.prompt)); n < 1 || n > 8000 {
		return v, schedErr("a schedule's prompt is 1 to 8000 characters")
	}
	var err error
	if v.times, err = ParseTimes(times); err != nil {
		return v, err
	}
	if days != nil {
		if v.days, err = ParseDays(*days); err != nil {
			return v, err
		}
	}
	if v.loc, err = LoadZone(tz); err != nil {
		return v, err
	}
	return v, nil
}

// ScheduleByID returns one schedule, with its next slot after now and its
// latest fire.
func (s *Store) ScheduleByID(ctx context.Context, id string, now time.Time) (Schedule, error) {
	if !isUUID(id) {
		return Schedule{}, ErrNotFound
	}
	x, err := scanSchedule(s.Pool.QueryRow(ctx, `SELECT `+scheduleCols+scheduleFrom+` WHERE s.id = $1`, id))
	if err != nil {
		return x, err
	}
	xs := []Schedule{x}
	err = s.fillSchedules(ctx, xs, now)
	return xs[0], err
}

// SchedulesFor lists an agent's schedules, oldest first.
func (s *Store) SchedulesFor(ctx context.Context, agentID string, now time.Time) ([]Schedule, error) {
	return s.schedulesWhere(ctx, now, `s.agent_id = $1`, agentID)
}

// SchedulesOwnedBy lists the schedules of ownerID's agents, by agent.
func (s *Store) SchedulesOwnedBy(ctx context.Context, ownerID string, now time.Time) ([]Schedule, error) {
	return s.schedulesWhere(ctx, now, `m.owner_id = $1`, ownerID)
}

func (s *Store) schedulesWhere(ctx context.Context, now time.Time, where string, args ...any) ([]Schedule, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+scheduleCols+scheduleFrom+` WHERE `+where+` ORDER BY m.handle, s.created_at`, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Schedule, error) { return scanSchedule(r) })
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Schedule{}
	}
	return out, s.fillSchedules(ctx, out, now)
}

// fillSchedules sets each schedule's next slot and latest fire.
func (s *Store) fillSchedules(ctx context.Context, xs []Schedule, now time.Time) error {
	ids := make([]string, len(xs))
	for i := range xs {
		xs[i].next(now)
		ids[i] = xs[i].ID
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT ON (f.schedule_id) f.schedule_id::text, `+fireCols+fireFrom+`
		WHERE f.schedule_id = ANY($1::uuid[]) AND f.error NOT LIKE '`+turnedAwayPrefix+`%' ORDER BY f.schedule_id, f.slot_at DESC, f.created_at DESC`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	last := map[string]*ScheduleFire{}
	for rows.Next() {
		var sid string
		f, err := scanFire(rows, &sid)
		if err != nil {
			return err
		}
		last[sid] = &f
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range xs {
		xs[i].LastFire = last[xs[i].ID]
	}
	return nil
}

const fireCols = `f.id, f.slot_at, f.error, f.runner, f.run_id, f.created_at,
	x.status, x.error, x.reply_message_id, x.started_at, x.finished_at, x.cost_usd::float8`

const fireFrom = ` FROM schedule_fires f LEFT JOIN agent_runs x ON x.id = f.run_id`

func scanFire(row pgx.Row, more ...any) (ScheduleFire, error) {
	var f ScheduleFire
	var fired time.Time
	var runStatus, runErr *string
	dest := append(more, &f.ID, &f.SlotAt, &f.Error, &f.Runner, &f.RunID, &fired,
		&runStatus, &runErr, &f.ReplyMessageID, &f.StartedAt, &f.FinishedAt, &f.CostUSD)
	if err := row.Scan(dest...); err != nil {
		return f, err
	}
	f.FiredAt = &fired
	switch {
	case f.Error != "" && strings.HasPrefix(f.Error, "refused: "):
		f.Status, f.Error = "refused", strings.TrimPrefix(f.Error, "refused: ")
	case f.Error != "":
		f.Status = "error"
	case runStatus == nil:
		f.Status = "unknown"
	case *runStatus == "done" && f.ReplyMessageID != nil:
		f.Status = "success"
	case *runStatus == "done":
		f.Status = "no_reply"
	default:
		f.Status = *runStatus
		if runErr != nil {
			f.Error = *runErr
		}
	}
	return f, nil
}

// ScheduleHistory lists a schedule's slots since since, newest first:
// fires with their runs' outcomes, failures runners reported, and missed
// slots (due while the schedule was active, more than ScheduleSlack ago,
// that no runner fired). At most limit.
func (s *Store) ScheduleHistory(ctx context.Context, x Schedule, since, now time.Time, limit int) ([]ScheduleFire, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+fireCols+fireFrom+` WHERE f.schedule_id = $1 AND f.slot_at >= $2
		ORDER BY f.slot_at DESC, f.created_at DESC LIMIT $3`, x.ID, since, limit)
	if err != nil {
		return nil, err
	}
	fires, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ScheduleFire, error) { return scanFire(r) })
	if err != nil {
		return nil, err
	}
	// A runner turned away is not the slot's outcome: it only explains a
	// slot nobody ran (0133).
	seen := map[int64]bool{}
	turned := map[int64][]string{}
	var out []ScheduleFire
	for _, f := range fires {
		if why, ok := strings.CutPrefix(f.Error, turnedAwayPrefix); ok {
			turned[f.SlotAt.Unix()] = append(turned[f.SlotAt.Unix()], orStr(f.Runner, "a runner")+": "+why)
			continue
		}
		seen[f.SlotAt.Unix()] = true
		out = append(out, f)
	}
	// Missed slots: from when it last became active (or since) until now
	// less the slack; while paused, until it was paused.
	from := since
	if x.ActiveSince.After(from) {
		from = x.ActiveSince
	}
	until := now.Add(-ScheduleSlack)
	if !x.Enabled && x.UpdatedAt.Before(until) {
		until = x.UpdatedAt
	}
	if loc, err := time.LoadLocation(x.TZ); err == nil {
		at := from.Add(-time.Second)
		for n := 0; n < 1000; n++ {
			t, ok := NextDue(x.Times, x.daysMask, loc, at)
			if !ok || t.After(until) {
				break
			}
			if !seen[t.Unix()] {
				why := "no runner fired it: every runner was off, asleep or offline"
				if ts := turned[t.Unix()]; len(ts) > 0 {
					slices.Sort(ts)
					why = "fired, but no runner could run it: " + strings.Join(ts, "; ")
				}
				out = append(out, ScheduleFire{SlotAt: t, Status: "missed", Error: why})
			}
			at = t
		}
	}
	slices.SortStableFunc(out, func(a, b ScheduleFire) int { return b.SlotAt.Compare(a.SlotAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []ScheduleFire{}
	}
	return out, nil
}

// UpdateSchedule changes a schedule. A change to its times, days or time
// zone, or a resume, starts it afresh from now: earlier slots never count
// as missed.
func (s *Store) UpdateSchedule(ctx context.Context, id string, in ScheduleInput, now time.Time) (Schedule, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		cur, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+scheduleFrom+` WHERE s.id = $1 FOR UPDATE OF s`, id))
		if err != nil {
			return err
		}
		name, prompt, times, tz, days := cur.Name, cur.Prompt, cur.Times, cur.TZ, cur.Days
		if in.Name != nil {
			name = *in.Name
		}
		if in.Prompt != nil {
			prompt = *in.Prompt
		}
		if in.Times != nil {
			times = in.Times
		}
		if in.Days != nil {
			days = *in.Days
		}
		if in.TZ != nil {
			tz = *in.TZ
		}
		v, err := checkSchedule(name, prompt, times, &days, tz)
		if err != nil {
			return err
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		restricted := cur.Restricted
		if in.Restricted != nil {
			restricted = *in.Restricted
		}
		since := cur.ActiveSince
		if !slices.Equal(v.times, cur.Times) || v.days != cur.daysMask || v.tz != cur.TZ || (enabled && !cur.Enabled) {
			since = now
		}
		_, err = tx.Exec(ctx, `UPDATE agent_schedules SET name = $2, prompt = $3, times = $4, days = $5, tz = $6, enabled = $7,
			active_since = $8, updated_at = $9, restricted = $10 WHERE id = $1`, id, v.name, v.prompt, v.times, v.days, v.tz, enabled, since, now, restricted)
		return err
	})
	if err != nil {
		return Schedule{}, err
	}
	return s.ScheduleByID(ctx, id, now)
}

// DeleteSchedule removes a schedule and its history. Its runs stay.
func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM agent_schedules WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FireDecision is the server's answer to a runner's fire.
type FireDecision struct {
	// Run: this runner fired the slot and the run is queued for it. When
	// false, the runner does nothing more.
	Run    bool      `json:"run"`
	RunID  string    `json:"run_id,omitempty"`
	SlotAt time.Time `json:"slot_at,omitzero"`
	// Reason says why not (or, with Run, "queued").
	Reason string `json:"reason"`
	// Remove: the schedule is gone (deleted, or no longer the caller's):
	// the runner removes its OS job. Sync: the runner's copy is stale
	// (no slot is due now): it fetches the schedules again.
	Remove bool `json:"remove,omitempty"`
	Sync   bool `json:"sync,omitempty"`
}

// FireSchedule is a runner's fire of schedule id at now: runnerKeyID is
// the runner's key, ownerID its owner. The first eligible fire for a slot
// queues a run bound to this runner and records the fire; any other fire
// is told not to run. A schedule acts for its agent's owner, as the
// owner's own request would: the agent's wake policy always lets its
// owner wake it, and the room's budget counts agent hand-offs, which this
// is not. The agent's daily runs still apply: past them the run is
// recorded as failed, and the fire with it.
func (s *Store) FireSchedule(ctx context.Context, id, runnerKeyID, ownerID string, now time.Time) (FireDecision, error) {
	var d FireDecision
	if !isUUID(id) {
		return FireDecision{Remove: true, Reason: "no such schedule"}, nil
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var agentID, roomID, handle, slug, tz, runtime, runner string
		var times []string
		var days int
		var enabled, canRun, hasRuntime bool
		var pin *string
		// Locking the schedule's row makes concurrent fires of it take
		// turns, so exactly one wins a slot.
		err := tx.QueryRow(ctx, `SELECT s.agent_id, s.room_id, m.handle, r.slug, s.tz, s.times, s.days, s.enabled, g.runtime, g.runner_key_id::text,
			m.status = 'active' AND o.status = 'active' AND r.status = 'active' AND r.retired_at IS NULL
				AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.member_id = m.id),
			COALESCE((SELECT u.runtimes ? g.runtime FROM runners u WHERE u.key_id = $3), false),
			COALESCE((SELECT `+runnerNameSQL("u")+` FROM runners u WHERE u.key_id = $3), '')
			FROM agent_schedules s JOIN members m ON m.id = s.agent_id JOIN members o ON o.id = m.owner_id
			JOIN agents g ON g.member_id = m.id JOIN rooms r ON r.id = s.room_id
			WHERE s.id = $1 AND m.owner_id = $2 FOR UPDATE OF s`, id, ownerID, runnerKeyID).
			Scan(&agentID, &roomID, &handle, &slug, &tz, &times, &days, &enabled, &runtime, &pin, &canRun, &hasRuntime, &runner)
		if errors.Is(err, pgx.ErrNoRows) {
			d = FireDecision{Remove: true, Reason: "the schedule was removed"}
			return nil
		}
		if err != nil {
			return err
		}
		if !enabled {
			d = FireDecision{Reason: "the schedule is paused"}
			return nil
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			d = FireDecision{Reason: "the schedule's time zone " + tz + " is unknown on the server"}
			return nil
		}
		slot, ok := SlotNear(times, days, loc, now)
		if !ok {
			d = FireDecision{Sync: true, Reason: "no slot is due now: the schedule changed, or this fire came late (a missed slot is not fired late)"}
			return nil
		}
		var winner string
		err = tx.QueryRow(ctx, `SELECT runner FROM schedule_fires WHERE schedule_id = $1 AND slot_at = $2 AND error = ''`, id, slot).Scan(&winner)
		if err == nil {
			d = FireDecision{SlotAt: slot, Reason: "runner " + orStr(winner, "another runner") + " already fired this slot"}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		turnAway := func(reason string) error {
			// Kept once per runner and slot, so a slot nobody ran says
			// which runners fired it and why they were turned away (0133).
			d = FireDecision{SlotAt: slot, Reason: reason}
			_, err := tx.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner_key_id, runner, error)
				SELECT $1, $2, $3, $4, $5 WHERE NOT EXISTS (SELECT 1 FROM schedule_fires WHERE schedule_id = $1 AND slot_at = $2 AND runner_key_id = $3)`,
				id, slot, runnerKeyID, runner, turnedAwayPrefix+reason)
			return err
		}
		if pin != nil && *pin != runnerKeyID {
			return turnAway("@" + handle + " is pinned to another runner")
		}
		if !hasRuntime {
			return turnAway("this runner's last heartbeat didn't report " + runtime + ", @" + handle + "'s runtime")
		}
		if !canRun {
			// Recorded once per slot, so the history says why nothing ran.
			msg := "refused: @" + handle + " can no longer run in #" + slug
			_, err := tx.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner_key_id, runner, error)
				SELECT $1, $2, $3, $4, $5 WHERE NOT EXISTS (SELECT 1 FROM schedule_fires WHERE schedule_id = $1 AND slot_at = $2 AND error NOT LIKE '`+turnedAwayPrefix+`%')`,
				id, slot, runnerKeyID, runner, msg)
			d = FireDecision{SlotAt: slot, Reason: strings.TrimPrefix(msg, "refused: ")}
			return err
		}
		runID, err := insertScheduledRun(ctx, tx, id, agentID, roomID, handle, runnerKeyID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner_key_id, runner, run_id) VALUES ($1, $2, $3, $4, $5)`,
			id, slot, runnerKeyID, runner, runID); err != nil {
			return err
		}
		d = FireDecision{Run: true, RunID: runID, SlotAt: slot, Reason: "queued"}
		return emitRun(ctx, tx, runID)
	})
	return d, err
}

// RunScheduleNow fires a schedule now, outside its times and paused or
// not (kolo schedule run): its run is not bound to a runner, and its slot
// is now.
func (s *Store) RunScheduleNow(ctx context.Context, id string, now time.Time) (runID string, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var agentID, roomID, handle, slug string
		var canRun bool
		err := tx.QueryRow(ctx, `SELECT s.agent_id, s.room_id, m.handle, r.slug,
			m.status = 'active' AND o.status = 'active' AND r.status = 'active' AND r.retired_at IS NULL
				AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.member_id = m.id)
			FROM agent_schedules s JOIN members m ON m.id = s.agent_id JOIN members o ON o.id = m.owner_id JOIN rooms r ON r.id = s.room_id
			WHERE s.id = $1 FOR UPDATE OF s`, id).Scan(&agentID, &roomID, &handle, &slug, &canRun)
		if err != nil {
			return notFound(err)
		}
		if !canRun {
			return schedErr("@%s can no longer run in #%s", handle, slug)
		}
		if runID, err = insertScheduledRun(ctx, tx, id, agentID, roomID, handle, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner, run_id) VALUES ($1, $2, 'run now', $3)`,
			id, now, runID); err != nil {
			return err
		}
		return emitRun(ctx, tx, runID)
	})
	return runID, err
}

// insertScheduledRun queues a schedule's run, bound to runnerKeyID when
// set, or records it as failed when the agent has used its daily runs.
func insertScheduledRun(ctx context.Context, tx pgx.Tx, scheduleID, agentID, roomID, handle, runnerKeyID string) (string, error) {
	limit, used, err := runBudget(ctx, tx, agentID)
	if err != nil {
		return "", err
	}
	status, errText := "queued", ""
	if limit > 0 && used >= limit {
		status, errText = "failed", LimitError(handle, limit)
	}
	var runID string
	err = tx.QueryRow(ctx, `INSERT INTO agent_runs (agent_id, room_id, reason, status, error, finished_at, schedule_id, bound_runner_key_id)
		VALUES ($1, $2, 'schedule', $3, $4, CASE WHEN $3 = 'failed' THEN now() END, $5, NULLIF($6,'')::uuid) RETURNING id`,
		agentID, roomID, status, errText, scheduleID, runnerKeyID).Scan(&runID)
	return runID, err
}

// ReportFireFailure records that a runner could not fire schedule id's
// slot nearest at (kolo would not start, the server was unreachable):
// the history shows it as an error with msg.
func (s *Store) ReportFireFailure(ctx context.Context, id, runnerKeyID, ownerID string, at time.Time, msg string) error {
	var tz, runner string
	var times []string
	var days int
	err := s.Pool.QueryRow(ctx, `SELECT s.tz, s.times, s.days, COALESCE((SELECT `+runnerNameSQL("u")+` FROM runners u WHERE u.key_id = $3), '')
		FROM agent_schedules s JOIN members m ON m.id = s.agent_id WHERE s.id = $1 AND m.owner_id = $2`, id, ownerID, runnerKeyID).
		Scan(&tz, &times, &days, &runner)
	if err != nil {
		return notFound(err)
	}
	slot := at
	if loc, err := time.LoadLocation(tz); err == nil {
		if t, ok := PrevDue(times, days, loc, at.Add(ScheduleSlack)); ok {
			slot = t
		}
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = "the runner could not fire it"
	}
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner_key_id, runner, error) VALUES ($1, $2, $3, $4, $5)`,
		id, slot, runnerKeyID, runner, msg)
	return err
}

// RunnerSchedules lists the schedules a runner of ownerID installs: every
// enabled one of the owner's agents. Which runner may run a slot is
// decided when it fires. Version changes whenever the list or any of its
// times does, so a runner can tell from a heartbeat that it must sync.
func (s *Store) RunnerSchedules(ctx context.Context, ownerID string) ([]Schedule, string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+scheduleCols+scheduleFrom+` WHERE m.owner_id = $1 AND s.enabled AND m.status = 'active'
		ORDER BY s.id`, ownerID)
	if err != nil {
		return nil, "", err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Schedule, error) { return scanSchedule(r) })
	if err != nil {
		return nil, "", err
	}
	if out == nil {
		out = []Schedule{}
	}
	return out, scheduleVersion(out), nil
}

// ScheduleVersion is RunnerSchedules' version alone, for the heartbeat.
func (s *Store) ScheduleVersion(ctx context.Context, ownerID string) (string, error) {
	_, v, err := s.RunnerSchedules(ctx, ownerID)
	return v, err
}

func scheduleVersion(xs []Schedule) string {
	if len(xs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, x := range xs {
		fmt.Fprintf(&b, "%s %s %d %s;", x.ID, strings.Join(x.Times, ","), x.daysMask, x.TZ)
	}
	return shortHash(b.String())
}

// scheduleLabelFor is the via label for a message posted with key keyID:
// "scheduled · <name>" when the key is the run token of a scheduled run,
// else "".
func scheduleLabelFor(ctx context.Context, q querier, keyID string) (string, error) {
	if keyID == "" {
		return "", nil
	}
	var name string
	err := q.QueryRow(ctx, `SELECT s.name FROM agent_runs x JOIN agent_schedules s ON s.id = x.schedule_id
		WHERE x.token_key_id = $1 AND x.reason = 'schedule'`, keyID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return ScheduleLabel + " · " + name, nil
}

// ScheduleTrigger returns a scheduled run's prompt, its schedule's name
// and whether the schedule is restricted (0162).
func (s *Store) ScheduleTrigger(ctx context.Context, runID string) (prompt, name string, restricted bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT s.prompt, s.name, s.restricted FROM agent_runs x JOIN agent_schedules s ON s.id = x.schedule_id WHERE x.id = $1`, runID).
		Scan(&prompt, &name, &restricted)
	return prompt, name, restricted, notFound(err)
}

// RoomLastSeq is the seq of the room's latest message (0 for none).
func (s *Store) RoomLastSeq(ctx context.Context, roomID string) (int64, error) {
	var seq int64
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM messages WHERE room_id = $1`, roomID).Scan(&seq)
	return seq, err
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:16]
}
