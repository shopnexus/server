package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/embedded"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

// visitsStream is the service name visits are copied to.
const visitsStream = "visits"

type logStreamKey struct{}

// logStream is where a context's lines go: the stream, and the server's too
// when copied.
type logStream struct {
	name string
	copy bool
}

// WithClientLogs makes the lines logged with ctx export under the client
// app's service name, a Loki stream apart from the server's own lines. For
// another app they stay with the server's.
func WithClientLogs(ctx context.Context, app string) context.Context {
	return context.WithValue(ctx, logStreamKey{}, logStream{name: app})
}

// WithVisitLogs also exports the lines logged with ctx under the service
// name visits, a small stream the Users dashboard counts people from.
func WithVisitLogs(ctx context.Context) context.Context {
	return context.WithValue(ctx, logStreamKey{}, logStream{name: visitsStream, copy: true})
}

// logStreams is the server's logger provider, with one more per stream.
type logStreams struct {
	embedded.LoggerProvider

	server  log.LoggerProvider
	streams map[string]log.LoggerProvider
}

// newLogStreams shares p with server, whose shutdown stops it for all.
func newLogStreams(server log.LoggerProvider, p sdklog.Processor, env string) *logStreams {
	s := &logStreams{server: server, streams: map[string]log.LoggerProvider{}}
	for _, name := range append([]string{visitsStream}, clientApps...) {
		s.streams[name] = sdklog.NewLoggerProvider(
			sdklog.WithResource(resource.NewSchemaless(semconv.ServiceName(name), semconv.DeploymentEnvironmentName(env))),
			sdklog.WithProcessor(p),
		)
	}
	return s
}

func (s *logStreams) Logger(name string, opts ...log.LoggerOption) log.Logger {
	l := &streamLogger{server: s.server.Logger(name, opts...), streams: make(map[string]log.Logger, len(s.streams))}
	for stream, p := range s.streams {
		l.streams[stream] = p.Logger(name, opts...)
	}
	return l
}

type streamLogger struct {
	embedded.Logger

	server  log.Logger
	streams map[string]log.Logger
}

func (l *streamLogger) Emit(ctx context.Context, r log.Record) {
	own := true
	if to, ok := ctx.Value(logStreamKey{}).(logStream); ok {
		if stream, ok := l.streams[to.name]; ok {
			stream.Emit(ctx, r)
			own = to.copy
		}
	}
	if own {
		l.server.Emit(ctx, r)
	}
}

// Enabled is the server's answer: every stream shares its processor.
func (l *streamLogger) Enabled(ctx context.Context, p log.EnabledParameters) bool {
	return l.server.Enabled(ctx, p)
}
