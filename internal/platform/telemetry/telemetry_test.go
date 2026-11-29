package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/shopnexus/server/internal/platform/config"
)

// Without an exporter, spans must still carry real ids, so logs, error bodies
// and the Trace-Id header stay correlated.
func TestSetupWithoutEndpointStillMintsTraceIDs(t *testing.T) {
	t.Parallel()
	_, shutdown, err := Setup(context.Background(), config.Config{ServiceName: "t"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown(context.Background())

	_, span := otel.Tracer("t").Start(context.Background(), "op")
	defer span.End()
	if !span.SpanContext().IsValid() {
		t.Fatalf("span context %v is not valid", span.SpanContext())
	}
}

// stopMetrics takes the gauges' last reading, so the server can close the
// pool after it; shutdown then reads none again.
func TestStopMetricsReadsGaugesBeforeShutdown(t *testing.T) {
	t.Parallel()
	collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer collector.Close()
	stopMetrics, shutdown, err := Setup(context.Background(), config.Config{ServiceName: "t", OTLPEndpoint: collector.URL}, "test")
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	m := otel.Meter("t")
	g := Must(m.Int64ObservableGauge("t.rows"))
	Must(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		reads.Add(1)
		o.ObserveInt64(g, 1)
		return nil
	}, g))
	if err := stopMetrics(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := reads.Load()
	if after == 0 {
		t.Fatal("stopMetrics took no last reading")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != after {
		t.Fatal("shutdown read the gauges again")
	}
}
