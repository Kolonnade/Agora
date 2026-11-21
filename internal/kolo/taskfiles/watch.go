package taskfiles

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// List fetches the tasks the key sees: every team's, or one team's (slug
// or id), or with room set, the tasks of that room's team.
func List(ctx context.Context, c *client.Client, team, room string) ([]Task, error) {
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	_, err := c.JSON(ctx, "GET", "/api/v1/tasks"+client.Query("team", team, "room", room), nil, &out)
	return out.Tasks, err
}

// Watcher keeps a Mirror in sync with Agora: a full sync on every
// (re)connect of the event stream and every Resync, and each task.created,
// task.updated and task.deleted event in between.
//
// Task events are sent to the room a task is announced in, so a member who
// is on the team but not in that room learns of the change only at the next
// full sync.
type Watcher struct {
	Client *client.Client
	Mirror *Mirror
	// Team limits the mirror to one team (slug or id); "" is every team
	// the key is on.
	Team string
	// Resync is how often to do a full sync anyway (default 5m).
	Resync time.Duration
	Logf   func(format string, args ...any)

	mu sync.Mutex
}

func (w *Watcher) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

// Sync does one full sync.
func (w *Watcher) Sync(ctx context.Context) (Changes, error) {
	ts, err := List(ctx, w.Client, w.Team, "")
	if err != nil {
		return Changes{}, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Mirror.Sync(ts)
}

func (w *Watcher) resync(ctx context.Context, why string) {
	c, err := w.Sync(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logf("tasks: sync (%s): %v", why, err)
		}
		return
	}
	if c.Written > 0 || c.Removed > 0 || why != "periodic" {
		w.logf("tasks: synced %s (%s): %s", w.Mirror.Root, why, c)
	}
}

// Run watches until ctx ends. It returns an error only when the key is
// rejected.
func (w *Watcher) Run(ctx context.Context) error {
	every := w.Resync
	if every <= 0 {
		every = 5 * time.Minute
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				w.resync(ctx, "periodic")
			}
		}
	}()
	// Keys see room events (task events among them) only with the firehose.
	st := &client.Stream{
		Client:   w.Client,
		Firehose: true,
		Logf:     w.logf,
		OnConnect: func(_ client.Event, reconnect bool) {
			why := "start"
			if reconnect {
				why = "reconnect"
			}
			w.resync(ctx, why)
		},
	}
	err := st.Run(ctx, func(ev client.Event) error {
		w.Handle(ctx, ev)
		return nil
	})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Handle applies one stream event to the mirror.
func (w *Watcher) Handle(ctx context.Context, ev client.Event) {
	switch ev.Type {
	case "task.created", "task.updated", "task.deleted":
	case "room.updated", "room.deleted", "room.restored", "member.removed":
		// A room linked or unlinked, deleted (with its tasks) or restored
		// (0032), or left.
		w.resync(ctx, ev.Type)
		return
	default:
		return
	}
	var t Task
	if json.Unmarshal(ev.Data, &t) != nil || !idRE.MatchString(t.ID) {
		return
	}
	if w.Team != "" && w.Team != t.Team && w.Team != t.TeamID {
		// Not this watcher's team, but it may have been until it moved.
		w.remove(t.ID)
		return
	}
	if ev.Type == "task.deleted" {
		w.remove(t.ID)
		return
	}
	// Fetch it with the key rather than trusting the event: a room member
	// who is not on the task's team receives the event but may not see
	// the task.
	var out struct {
		Task Task `json:"task"`
	}
	if _, err := w.Client.JSON(ctx, "GET", "/api/v1/tasks/"+client.Esc(t.ID), nil, &out); err != nil {
		if client.IsStatus(err, 404) {
			w.remove(t.ID)
		} else if ctx.Err() == nil {
			w.logf("tasks: fetching task %s: %v", ShortID(t.ID), err)
		}
		return
	}
	if w.Team != "" && w.Team != out.Task.Team && w.Team != out.Task.TeamID {
		w.remove(t.ID)
		return
	}
	w.mu.Lock()
	wrote, err := w.Mirror.Put(out.Task)
	var moved bool
	if err == nil {
		// A task that moved team leaves its file in the old team's folder.
		moved, err = w.Mirror.RemoveStale(out.Task)
	}
	w.mu.Unlock()
	switch {
	case err != nil:
		w.logf("tasks: writing task %s: %v", ShortID(t.ID), err)
	case moved:
		w.logf("tasks: %s %s (%s, moved from another team)", ev.Type, w.Mirror.Path(out.Task), out.Task.Status)
	case wrote:
		w.logf("tasks: %s %s (%s)", ev.Type, w.Mirror.Path(out.Task), out.Task.Status)
	}
}

func (w *Watcher) remove(id string) {
	w.mu.Lock()
	removed, err := w.Mirror.Remove(id)
	w.mu.Unlock()
	if err != nil {
		w.logf("tasks: removing task %s: %v", ShortID(id), err)
	} else if removed {
		w.logf("tasks: removed task %s", ShortID(id))
	}
}
