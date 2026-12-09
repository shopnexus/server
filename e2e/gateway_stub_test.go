package e2e

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/agent/worker"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/provider/bifrost"
	"github.com/shopnexus/server/internal/provider/bifrost/bifrosttest"
)

// serverCallers are the virtual keys the server's code calls with, which
// the reconciler makes at start.
var serverCallers = []string{"server-search", "server-embed-index", "server-embed-search", "server-assist", "server-trust"}

// newGateway is Bifrost for one e2e server: the stack's two providers and
// their catalogs, each server caller's calls going to the stub that plays
// its model.
func newGateway() *bifrosttest.Fake {
	f := bifrosttest.New()
	f.SetProviders(
		bifrost.Provider{Name: "openrouter", BaseURL: "https://openrouter.ai/api", Status: "active"},
		bifrost.Provider{Name: "upstream", BaseURL: "http://upstream.e2e.test/v1", Status: "active", Custom: "openai"},
	)
	f.SetCatalog("openrouter",
		bifrost.Model{Name: "google/gemini-3.6-flash", Provider: "openrouter", Input: new(7.5e-7), Output: new(3.75e-6)},
		bifrost.Model{Name: "baai/bge-m3", Provider: "openrouter", Input: new(1e-8), Output: new(0.0)},
		bifrost.Model{Name: "qwen/qwen3-embedding-8b", Provider: "openrouter", Input: new(1e-8), Output: new(0.0)},
	)
	f.SetCatalog("upstream", bifrost.Model{Name: "claude-haiku-5-5", Provider: "upstream"},
		bifrost.Model{Name: "claude-sonnet-5-5", Provider: "upstream"})
	f.SetUpstream("server-search", model.url())
	f.SetUpstream("server-embed-index", embedder.url())
	f.SetUpstream("server-embed-search", embedder.url())
	f.SetUpstream("server-assist", assistStub.url())
	f.SetUpstream("server-trust", scamStub.url())
	return f
}

// ownGateway gives a second server a Bifrost of its own, so its reconciler,
// on a database of its own, leaves the shared one's keys alone.
func ownGateway(t *testing.T) string {
	t.Helper()
	f := newGateway()
	t.Cleanup(f.Close)
	return f.URL()
}

// gatewayReady sends the agent's reconcile job and waits for it to make
// the server callers' keys. The server sends it itself only a minute after
// it starts (its first tick), so the job is sent here; until Restate has
// registered the server's services the send fails, and is tried again.
func gatewayReady(cfg config.RestateConfig) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	jobs := ingress.ServiceSend[string](ingress.NewClient(cfg.IngressURL), cfg.ServicePrefix+worker.JobsService, "Run")
	sent := false
	var sendErr error
	for {
		if !sent {
			_, sendErr = jobs.Send(ctx, worker.JobGateway, restate.WithIdempotencyKey("e2e-gateway"))
			sent = sendErr == nil
		}
		keys := gateway.Keys()
		if !slices.ContainsFunc(serverCallers, func(c string) bool { _, ok := keys[c]; return !ok }) {
			return nil
		}
		select {
		case <-ctx.Done():
			if !sent {
				return fmt.Errorf("send the reconcile job: %w", sendErr)
			}
			return errors.New("the server made no Bifrost keys in 30 s")
		case <-tick.C:
		}
	}
}
