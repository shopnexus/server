// Package cache keeps values a process read for a while: reference data and
// reads that are the same for every caller.
package cache

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type entry[V any] struct {
	v  V
	at time.Time
}

// Map keeps values by key for a TTL and holds at most size of them. Values
// are shared between callers, so a caller must not change one.
type Map[V any] struct {
	ttl   time.Duration
	size  int
	now   func() time.Time
	mu    sync.Mutex
	kept  map[string]entry[V]
	reads singleflight.Group
}

// New is a Map that keeps each value for ttl and at most size values.
func New[V any](ttl time.Duration, size int, now func() time.Time) *Map[V] {
	return &Map[V]{ttl: ttl, size: size, now: now, kept: map[string]entry[V]{}}
}

// Get returns key's value while it is fresh.
func (m *Map[V]) Get(key string) (V, bool) {
	now := m.now()
	m.mu.Lock()
	e, ok := m.kept[key]
	m.mu.Unlock()
	if !ok || now.Sub(e.at) >= m.ttl {
		var zero V
		return zero, false
	}
	return e.v, true
}

// Put keeps v under key. A full map first drops what expired, then, still
// full, a tenth of what it holds.
func (m *Map[V]) Put(key string, v V) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.kept[key]; !ok && len(m.kept) >= m.size {
		for k, e := range m.kept {
			if now.Sub(e.at) >= m.ttl {
				delete(m.kept, k)
			}
		}
		for k := range m.kept {
			if len(m.kept) < m.size*9/10 {
				break
			}
			delete(m.kept, k)
		}
	}
	m.kept[key] = entry[V]{v: v, at: now}
}

// Load returns key's fresh value, or reads it and keeps it. The callers
// that miss a key together share one read, which ignores their
// cancellation so that one leaving fails no other. A failed read is not
// kept.
func (m *Map[V]) Load(ctx context.Context, key string, read func(context.Context) (V, error)) (V, error) {
	if v, ok := m.Get(key); ok {
		return v, nil
	}
	shared := m.reads.DoChan(key, func() (any, error) {
		v, err := read(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		m.Put(key, v)
		return v, nil
	})
	var zero V
	select {
	case r := <-shared:
		if r.Err != nil {
			return zero, r.Err
		}
		v, ok := r.Val.(V)
		if !ok {
			return zero, fmt.Errorf("the shared read returned %T", r.Val)
		}
		return v, nil
	case <-ctx.Done():
		return zero, fmt.Errorf("wait for the shared read: %w", context.Cause(ctx))
	}
}
