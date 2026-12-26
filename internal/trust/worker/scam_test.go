package worker_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/restatex/restatetest"
	"github.com/shopnexus/server/internal/platform/testenv"
	"github.com/shopnexus/server/internal/trust/service"
	"github.com/shopnexus/server/internal/trust/worker"
)

// checks stands in for ScamCheck and records the conversations it runs.
type checks struct {
	prefix string
	mu     *sync.Mutex
	keys   *[]string
}

func (c checks) ServiceName() string { return c.prefix + service.ScamCheckName }

func (c checks) Run(ctx restate.ObjectContext) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.keys = append(*c.keys, restate.Key(ctx))
	return nil
}

// eraser records ClearAccount and CheckMessage.
type eraser struct {
	service.Service

	mu      *sync.Mutex
	deleted *[]uuid.UUID
	read    *[]uuid.UUID
	// asks are the conversations of the messages worth a check.
	asks map[uuid.UUID]uuid.UUID
}

func (e eraser) CheckMessage(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	*e.read = append(*e.read, id)
	return e.asks[id], nil
}

func (e eraser) ClearAccount(_ context.Context, id uuid.UUID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	*e.deleted = append(*e.deleted, id)
	return nil
}

func TestScamWorker(t *testing.T) {
	t.Parallel()
	prefix := restatetest.Prefix()
	mu := &sync.Mutex{}
	var keys []string
	var deleted, read []uuid.UUID
	suspicious, conversation := uuid.NewV7(), uuid.NewV7()
	w := worker.ScamWorker{
		Prefix: prefix,
		Trust:  eraser{mu: mu, deleted: &deleted, read: &read, asks: map[uuid.UUID]uuid.UUID{suspicious: conversation}}, Model: true,
	}
	client := restatetest.Start(t, restate.Reflect(w), restate.Reflect(checks{prefix: prefix, mu: mu, keys: &keys}))
	send := func(handler string, e events.Event) {
		t.Helper()
		if _, err := ingress.Service[events.Event, restate.Void](client, w.ServiceName(), handler).Request(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uuid.UUID{uuid.NewV7(), suspicious} {
		send("MessageSent", events.Event{ID: uuid.NewV7(), Kind: events.MessageSent, SubjectID: id, OccurredAt: time.Now()})
	}
	gone := uuid.NewV7()
	send("AccountDeleted", events.Event{ID: uuid.NewV7(), Kind: events.AccountDeleted, SubjectID: gone, OccurredAt: time.Now()})
	testenv.Eventually(t, 10*time.Second, func() error {
		mu.Lock()
		defer mu.Unlock()
		if len(keys) != 1 || keys[0] != conversation.String() {
			return fmt.Errorf("checks ran for %v", keys)
		}
		return nil
	})
	mu.Lock()
	defer mu.Unlock()
	// The rules read every message; only a suspicious one goes to the model.
	if len(read) != 2 {
		t.Fatalf("the rules read %v", read)
	}
	if len(deleted) != 1 || deleted[0] != gone {
		t.Fatalf("deleted %v", deleted)
	}
}
