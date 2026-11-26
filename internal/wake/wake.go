// Package wake lets waiters sleep until something for their key happens
// (0118): a runner's claim long-poll waits on its owner's id and is woken
// when Postgres announces claimable work for that owner, instead of
// querying the database every second.
package wake

import "sync"

// Waker hands out per-key channels that close when the key is woken.
type Waker struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

// New returns an empty Waker.
func New() *Waker { return &Waker{m: map[string]chan struct{}{}} }

// Chan returns a channel that closes at the next Wake(key) or WakeAll.
// Take it before checking for work, so a wake between the check and the
// wait is not lost.
func (w *Waker) Chan(key string) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	ch := w.m[key]
	if ch == nil {
		ch = make(chan struct{})
		w.m[key] = ch
	}
	return ch
}

// Wake wakes everyone waiting on key.
func (w *Waker) Wake(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ch := w.m[key]; ch != nil {
		close(ch)
		delete(w.m, key)
	}
}

// WakeAll wakes every waiter, for when announcements may have been missed
// (the listening connection was lost).
func (w *Waker) WakeAll() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, ch := range w.m {
		close(ch)
		delete(w.m, k)
	}
}
