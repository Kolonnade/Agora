package system1

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// ContextSelector chooses a run's context at claim time (api.Config's
// SelectContext). It asks Laya through its own clients, with a longer
// timeout than routing's: one question per earlier message.
type ContextSelector struct {
	Ask      Asker
	Settings ContextSettings
	// Timeout bounds one selection (default 10s); past it the run gets the
	// plain recent window.
	Timeout time.Duration
	Log     *slog.Logger
}

// CtxFromMessage is a stored message as the selector reads it. A message
// posted through an API key counts as an agent's (a program wrote it).
func CtxFromMessage(m store.Message) CtxMsg {
	c := CtxMsg{ID: m.ID, Author: m.Author.Name, Handle: m.Author.Handle, Agent: m.Author.Kind == "agent" || (m.Via != nil && m.Via.KeyID != ""), Body: m.Body}
	if c.Author == "" {
		c.Author = m.Author.Handle
	}
	for _, a := range m.Attachments {
		c.Files = append(c.Files, a.Filename)
	}
	if m.Task != nil {
		c.Task = m.Task.Status
	}
	return c
}

// Select keeps the messages before trigger that its agent needs.
func (s *ContextSelector) Select(ctx context.Context, trigger store.Message, before []store.Message, thread bool) ([]bool, error) {
	if s == nil || s.Ask == nil {
		return nil, errors.New("system1: context selection is off")
	}
	start := time.Now()
	c := ContextCase{Trigger: CtxFromMessage(trigger), Thread: thread}
	for _, m := range before {
		c.Before = append(c.Before, CtxFromMessage(m))
	}
	f := AnalyzeContext(c, s.Settings)
	prompts := ContextPrompts(c, f)
	var ans Answers
	if len(prompts) > 0 {
		t := s.Timeout
		if t <= 0 {
			t = 10 * time.Second
		}
		actx, cancel := context.WithTimeout(ctx, t)
		defer cancel()
		var err error
		if ans, err = s.Ask.Ask(actx, prompts); err != nil {
			return nil, err
		}
	}
	d := DecideContext(c, f, ans, s.Settings)
	kept, byCode := 0, map[string]int{}
	for i, k := range d.Keep {
		if k {
			kept++
		}
		if Kept(f.Reason[i]) {
			byCode[f.Reason[i]]++
		}
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	log.Info("system1 context", "room", trigger.Room, "message", trigger.ID, "read", len(before), "kept", kept,
		"asked", d.Asked, "kept_by_model", d.KeptByModel, "by_code", byCode, "vague", f.Vague, "ms", time.Since(start).Milliseconds())
	return d.Keep, nil
}
