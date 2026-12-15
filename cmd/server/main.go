// Command server runs the shopnexus API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/KimMachineGun/automemlimit/memlimit"

	"github.com/shopnexus/server/internal/app"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/telemetry"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromDotEnv(".env")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stopMetrics, shutdownTelemetry, err := telemetry.Setup(ctx, cfg, version())
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	log := telemetry.NewLogger(os.Stdout, cfg.LogFormat, cfg.LogLevel)
	slog.SetDefault(log)
	// GC works harder near the container's memory limit instead of the
	// process being OOM-killed; Set logs its own failure.
	_, _ = memlimit.Set(memlimit.WithLogger(log))
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if flushErr := shutdownTelemetry(flushCtx); flushErr != nil {
			log.Error("telemetry shutdown", "err", flushErr)
		}
	}()

	go serveProfiles(log)

	a, err := app.New(ctx, cfg, log)
	if err != nil {
		return fmt.Errorf("start app: %w", err)
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           a.Handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	// Shutdown waits for every request; an open event stream never ends on
	// its own.
	srv.RegisterOnShutdown(a.CloseStreams)

	serveErr := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err = <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.Join(err, stopMetrics(context.Background()), a.Close(context.Background()))
		}
	case <-ctx.Done():
		log.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	// The gauges' last reading needs the pool, which a.Close closes.
	if merr := stopMetrics(shutdownCtx); merr != nil {
		log.Warn("stop metrics", "err", merr)
	}
	if cerr := a.Close(shutdownCtx); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	log.Info("shutdown complete")
	return nil
}

// ProfileAddr serves Go's profiles on loopback only, reached through
// kubectl port-forward.
const ProfileAddr = "127.0.0.1:6060"

// serveProfiles serves the profiles until the process ends; a busy port
// leaves the server without them.
func serveProfiles(log *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	srv := &http.Server{Addr: ProfileAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Warn("profiles not served", "addr", ProfileAddr, "err", err)
	}
}

// version is the VCS revision the binary was built from, or "dev".
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:7]
		}
	}
	return "dev"
}
