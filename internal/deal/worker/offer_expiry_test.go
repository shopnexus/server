package worker_test

import (
	"context"
	"sync"
	"testing"
	"time"
	"uuid"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/deal/worker"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/restatex/restatetest"
)

// expiryRecorder is a deal service whose moves are two open prices, due
// now, and that records ExpireOffer.
type expiryRecorder struct {
	service.Service

	waits   []service.OfferWait
	mu      *sync.Mutex
	expired *[]time.Time
}

func (r expiryRecorder) OfferWaits(context.Context, uuid.UUID, []uuid.UUID) ([]service.OfferWait, error) {
	return r.waits, nil
}

func (r expiryRecorder) ExpireOffer(_ context.Context, _ uuid.UUID, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.expired = append(*r.expired, at)
	return nil
}

// A redelivered deal.moved schedules no second expiry of the same move.
func TestOfferExpiry(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	var expired []time.Time
	mu := &sync.Mutex{}
	r := expiryRecorder{
		waits:   []service.OfferWait{{MoveID: uuid.NewV7(), At: at}, {MoveID: uuid.NewV7(), At: at.Add(time.Second)}},
		mu:      mu,
		expired: &expired,
	}
	w := worker.OfferExpiry{Prefix: restatetest.Prefix(), Deals: r}
	client := restatetest.Start(t, restate.Reflect(w))
	e := events.Event{ID: uuid.NewV7(), Kind: events.DealMoved, SubjectID: uuid.NewV7(), OccurredAt: at}
	for range 2 {
		if _, err := ingress.Service[events.Event, restate.Void](client, w.ServiceName(), "Moved").Request(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(expired)
	}
	for deadline := time.Now().Add(10 * time.Second); count() < 2 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond) // room for a second send to land
	mu.Lock()
	defer mu.Unlock()
	if len(expired) != 2 {
		t.Fatalf("expired %v", expired)
	}
	seen := map[time.Time]bool{expired[0].UTC(): true, expired[1].UTC(): true}
	if !seen[at] || !seen[at.Add(time.Second)] {
		t.Fatalf("expired %v, want %v and one second later", expired, at)
	}
}
