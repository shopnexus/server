package telemetry

import (
	"context"
	"log/slog"
	"reflect"
	"testing"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

// services keeps the service names each line was exported under.
type services map[string][]string

func (s services) Export(_ context.Context, rs []sdklog.Record) error {
	for i := range rs {
		v, _ := rs[i].Resource().Set().Value("service.name")
		line := rs[i].Body().AsString()
		s[line] = append(s[line], v.AsString())
	}
	return nil
}
func (services) Shutdown(context.Context) error   { return nil }
func (services) ForceFlush(context.Context) error { return nil }

func TestLogStreams(t *testing.T) {
	t.Parallel()
	got := services{}
	p := sdklog.NewSimpleProcessor(got)
	server := sdklog.NewLoggerProvider(sdklog.WithProcessor(p),
		sdklog.WithResource(resource.NewSchemaless(semconv.ServiceName("server"))))
	l := slog.New(otelslog.NewHandler("server", otelslog.WithLoggerProvider(newLogStreams(server, p, "test"))))

	l.InfoContext(t.Context(), "own")
	l.InfoContext(WithClientLogs(t.Context(), "website"), "web")
	l.InfoContext(WithClientLogs(t.Context(), "android"), "app")
	l.InfoContext(WithClientLogs(t.Context(), "tv"), "unknown")
	l.InfoContext(WithVisitLogs(t.Context()), "visit")

	want := services{"own": {"server"}, "web": {"website"}, "app": {"android"}, "unknown": {"server"}, "visit": {"visits", "server"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
