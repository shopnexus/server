package worker_test

import (
	"context"
	"sync"
	"testing"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/restatex/restatetest"
	"github.com/shopnexus/server/internal/trust/service"
	"github.com/shopnexus/server/internal/trust/worker"
)

// eraser records ClearAccount and CheckMessage.
type eraser struct {
	service.Service

	mu      *sync.Mutex
	deleted *[]uuid.UUID
	read    *[]uuid.UUID
}

func (e eraser) CheckMessage(_ context.Context, id uuid.UUID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	*e.read = append(*e.read, id)
	return nil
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
	var deleted, read []uuid.UUID
	message := uuid.NewV7()
	w := worker.ScamWorker{Prefix: prefix, Trust: eraser{mu: mu, deleted: &deleted, read: &read}}
	client := restatetest.Start(t, restate.Reflect(w))
	send := func(handler string, e events.Event) {
		t.Helper()
		if _, err := ingress.Service[events.Event, restate.Void](client, w.ServiceName(), handler).Request(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	send("MessageSent", events.Event{ID: uuid.NewV7(), Kind: events.MessageSent, SubjectID: message, OccurredAt: time.Now()})
	gone := uuid.NewV7()
	send("AccountDeleted", events.Event{ID: uuid.NewV7(), Kind: events.AccountDeleted, SubjectID: gone, OccurredAt: time.Now()})
	mu.Lock()
	defer mu.Unlock()
	if len(read) != 1 || read[0] != message {
		t.Fatalf("checked %v", read)
	}
	if len(deleted) != 1 || deleted[0] != gone {
		t.Fatalf("deleted %v", deleted)
	}
}
