package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// retryAfter is how long an error is used again. It may be over long before a new answer would
// be due.
const retryAfter = 30 * time.Second

// kept has answers about things that people select, so that Proxmox isn't asked more often the
// more people look.
type kept[T any] struct {
	mu      sync.Mutex
	entries map[string]*keptEntry[T]
}

type keptEntry[T any] struct {
	until time.Time // when it can be forgotten; guarded by kept.mu

	mu     sync.Mutex // held while Proxmox is asked, so that others wait for the same answer
	done   bool
	answer T
	err    error
}

// get returns the entry of a key. It forgets old ones, so there are never more than what
// people looked at a short time ago.
func (c *kept[T]) get(key string, now time.Time, keep time.Duration) *keptEntry[T] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*keptEntry[T]{}
	}
	for k, e := range c.entries {
		if !now.Before(e.until) {
			delete(c.entries, k)
		}
	}
	if c.entries[key] == nil {
		c.entries[key] = &keptEntry[T]{until: now.Add(keep)}
	}
	return c.entries[key]
}

func (c *kept[T]) retrySoon(e *keptEntry[T], now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.until = now.Add(retryAfter)
}

// readKept returns what is kept under a key, or asks for it.
func readKept[T any](ctx context.Context, s *Server, c *kept[T], key string, keep time.Duration, ask func(context.Context) (T, error)) (T, error) {
	e := c.get(key, s.now(), keep)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.done {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		e.answer, e.err = ask(ctx)
		e.done = true
		if e.err != nil {
			c.retrySoon(e, s.now())
			if !proxmox.IsStatus(e.err, http.StatusForbidden) {
				s.log.Error(e.err, "Proxmox can't be read for the web page", "item", key)
			}
		}
	}
	return e.answer, e.err
}

// serveKept answers with what is kept under a key, or asks for it.
func serveKept[T any](s *Server, w http.ResponseWriter, r *http.Request, c *kept[T], key string, keep time.Duration, ask func(context.Context) (T, error)) {
	answer, err := readKept(r.Context(), s, c, key, keep, ask)
	switch {
	case proxmox.IsStatus(err, http.StatusForbidden):
		http.Error(w, "the token may not read this", http.StatusForbidden)
	case err != nil:
		// The details, such as addresses, are for the log.
		http.Error(w, "Proxmox can't be read at the moment; see the log of the web page's pod", http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			s.log.V(1).Info("the page's connection was lost", "cause", err.Error())
		}
	}
}
