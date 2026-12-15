package cache_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/shopnexus/server/internal/platform/cache"
)

func TestMap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	m := cache.New[int](time.Minute, 10, func() time.Time { return now })
	reads := 0
	read := func(context.Context) (int, error) {
		reads++
		return reads, nil
	}

	for range 3 {
		if v, err := m.Load(ctx, "a", read); err != nil || v != 1 {
			t.Fatalf("Load = %d, %v; want 1", v, err)
		}
	}
	if reads != 1 {
		t.Fatalf("reads within the TTL = %d, want 1", reads)
	}

	now = now.Add(time.Minute)
	if _, ok := m.Get("a"); ok {
		t.Fatal("Get returned a value past its TTL")
	}
	if v, _ := m.Load(ctx, "a", read); v != 2 {
		t.Fatalf("Load after the TTL = %d, want a new read", v)
	}

	now = now.Add(time.Minute)
	if _, err := m.Load(ctx, "a", func(context.Context) (int, error) { return 0, errors.New("db down") }); err == nil {
		t.Fatal("a failed read returned no error")
	}
	if _, ok := m.Get("a"); ok {
		t.Fatal("a failed read was kept")
	}
}

func TestMapStaysWithinItsSize(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	m := cache.New[int](time.Minute, 10, func() time.Time { return now })
	for i := range 10 {
		m.Put(strconv.Itoa(i), i)
	}
	m.Put("new", 10)
	if v, ok := m.Get("new"); !ok || v != 10 {
		t.Fatal("a full map refused a new value")
	}
	held := 0
	for i := range 10 {
		if _, ok := m.Get(strconv.Itoa(i)); ok {
			held++
		}
	}
	if held >= 10 {
		t.Fatalf("a full map dropped nothing: %d of 10 old values left", held)
	}
}

func TestMapSharesOneRead(t *testing.T) {
	t.Parallel()
	m := cache.New[int](time.Minute, 10, time.Now)
	release := make(chan struct{})
	var mu sync.Mutex
	reads := 0
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			v, err := m.Load(context.Background(), "k", func(context.Context) (int, error) {
				mu.Lock()
				reads++
				mu.Unlock()
				<-release
				return 7, nil
			})
			if err != nil || v != 7 {
				t.Errorf("Load = %d, %v", v, err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if reads != 1 {
		t.Fatalf("reads = %d, want one shared read", reads)
	}
}
