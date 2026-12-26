// Package app builds every dependency of the server by hand. cmd/server and
// the e2e tests both start the server through New.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/platform/mailview"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/jackc/pgx/v5/pgxpool"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/api"
	"github.com/shopnexus/server/internal/account"
	accountsvc "github.com/shopnexus/server/internal/account/service"
	"github.com/shopnexus/server/internal/agent"
	"github.com/shopnexus/server/internal/ai"
	aisvc "github.com/shopnexus/server/internal/ai/service"
	"github.com/shopnexus/server/internal/assist"
	"github.com/shopnexus/server/internal/beacon"
	"github.com/shopnexus/server/internal/boost"
	boostdomain "github.com/shopnexus/server/internal/boost/domain"
	"github.com/shopnexus/server/internal/catalog"
	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	catalogsvc "github.com/shopnexus/server/internal/catalog/service"
	"github.com/shopnexus/server/internal/chat"
	chatsvc "github.com/shopnexus/server/internal/chat/service"
	chototmodule "github.com/shopnexus/server/internal/chotot"
	"github.com/shopnexus/server/internal/console"
	consoledomain "github.com/shopnexus/server/internal/console/domain"
	consolesvc "github.com/shopnexus/server/internal/console/service"
	"github.com/shopnexus/server/internal/deal"
	dealdomain "github.com/shopnexus/server/internal/deal/domain"
	dealsvc "github.com/shopnexus/server/internal/deal/service"
	"github.com/shopnexus/server/internal/discovery"
	"github.com/shopnexus/server/internal/discovery/reader"
	"github.com/shopnexus/server/internal/erasure"
	"github.com/shopnexus/server/internal/feedback"
	"github.com/shopnexus/server/internal/media"
	"github.com/shopnexus/server/internal/monitoring"
	"github.com/shopnexus/server/internal/notification"
	paymentmodule "github.com/shopnexus/server/internal/payment"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/geoip"
	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/platform/module"
	"github.com/shopnexus/server/internal/platform/objectstore"
	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/relay"
	"github.com/shopnexus/server/internal/platform/restatex"
	"github.com/shopnexus/server/internal/platform/secret"
	"github.com/shopnexus/server/internal/platform/stream"
	"github.com/shopnexus/server/internal/provider/bifrost"
	"github.com/shopnexus/server/internal/provider/carrier"
	"github.com/shopnexus/server/internal/provider/chotot"
	"github.com/shopnexus/server/internal/provider/email"
	"github.com/shopnexus/server/internal/provider/embed"
	"github.com/shopnexus/server/internal/provider/firebase"
	"github.com/shopnexus/server/internal/provider/google"
	"github.com/shopnexus/server/internal/provider/indexnow"
	"github.com/shopnexus/server/internal/provider/payment"
	"github.com/shopnexus/server/internal/provider/push"
	"github.com/shopnexus/server/internal/screen"
	"github.com/shopnexus/server/internal/shipping"
	"github.com/shopnexus/server/internal/support"
	"github.com/shopnexus/server/internal/trust"
	"github.com/shopnexus/server/internal/trust/scamgate"
	"github.com/shopnexus/server/migrations"
)

// App is the assembled server.
type App struct {
	Handler  http.Handler
	router   *httpx.Router
	pool     *pgxpool.Pool
	endpoint *restatex.Endpoint
	adminURL string
	hub      *stream.Hub
	relay    *relay.Relay
	agent    *agent.Mounted
	// closeAI releases module ai's models; nil when none are loaded.
	closeAI func()
	// geo names the access log's countries; nil without GEOIP_DB.
	geo *geoip.DB
	// stop cancels the event bus, the stream hub and the agent module,
	// which run in bg.
	stop context.CancelFunc
	bg   sync.WaitGroup
}

// Option changes how New builds the app.
type Option func(*options)

type options struct {
	push       push.Sender
	email      email.Sender
	hasher     consoledomain.Hasher
	ai         *ai.Engines
	connectors *http.Client
	github     agent.GitHub
}

// WithPushSender replaces the sender the configuration picks; e2e tests
// read pushes from theirs.
func WithPushSender(s push.Sender) Option { return func(o *options) { o.push = s } }

// WithEmailSender replaces the sender EMAIL_SENDER picks; e2e tests read
// codes from theirs.
func WithEmailSender(s email.Sender) Option { return func(o *options) { o.email = s } }

// WithPasswordHasher sets the argon2id parameters of new member passwords;
// tests pass consoledomain.Fast.
func WithPasswordHasher(h consoledomain.Hasher) Option { return func(o *options) { o.hasher = h } }

// WithAIEngines gives module ai these engines in place of the models
// AI_* names, which are then not loaded; tests pass fakes.
func WithAIEngines(e ai.Engines) Option { return func(o *options) { o.ai = &e } }

// WithConnectorClient replaces the client that reaches the console agent's
// connectors, which dials only public addresses; e2e tests reach theirs on
// loopback.
func WithConnectorClient(c *http.Client) Option { return func(o *options) { o.connectors = c } }

// WithGitHub replaces GitHub, where the console agent's plugin
// marketplaces are read; e2e tests serve theirs.
func WithGitHub(g agent.GitHub) Option { return func(o *options) { o.github = g } }

// Routes lists every registered route, for the route-versus-spec test.
func (a *App) Routes() []httpx.Route { return a.router.Routes() }

// carrierTimeout bounds a call to GHTK or GHN.
const carrierTimeout = 20 * time.Second

// paymentTimeout bounds a call to SePay's order API.
const paymentTimeout = 30 * time.Second

// gatewayTimeout bounds one call to Bifrost's admin API.
const gatewayTimeout = 30 * time.Second

// New builds the server for cfg and starts its background work. It refuses to
// start while migrations are pending, so the server never runs against an
// older schema.
func New(ctx context.Context, cfg config.Config, log *slog.Logger, opts ...Option) (_ *App, err error) {
	o := options{hasher: consoledomain.Production}
	for _, opt := range opts {
		opt(&o)
	}
	// config.Load checks the key too; this catches a Config built by hand.
	if len(cfg.Auth.OTPKey) < 32 {
		return nil, errors.New("OTP_KEY missing from config; make run adds it to .env")
	}
	if cfg.Role == config.RoleAI {
		return newAI(ctx, cfg, log, o)
	}
	if cfg.Env == config.EnvProd && cfg.Firebase.TestNumbers {
		return nil, errors.New("APP_ENV=prod with PNV_TEST_NUMBERS=true; test numbers would sign in")
	}
	sender := o.push
	switch {
	case sender != nil:
	case len(cfg.Push.Credentials) > 0:
		// The sender keeps this context to refresh its token, so it is not ctx.
		fcm, fcmErr := push.NewFCM(context.Background(), httpx.NewClient(0), cfg.Push.Credentials, cfg.Firebase.ProjectID)
		if fcmErr != nil {
			return nil, fmt.Errorf("push: %w", fcmErr)
		}
		sender = fcm
	case cfg.Env == config.EnvProd:
		return nil, errors.New("APP_ENV=prod with FCM_CREDENTIALS empty; pushes would only be logged")
	default:
		sender = push.LogSender{Log: log}
	}
	mailer := o.email
	switch {
	case mailer != nil:
	case cfg.Email.Sender == "resend":
		mailer = email.NewResend(httpx.NewClient(10*time.Second), cfg.Email.ResendAPIKey, cfg.Email.From)
	case cfg.Env == config.EnvProd:
		return nil, errors.New("APP_ENV=prod with EMAIL_SENDER=log; mail would only be logged")
	default:
		mailer = email.LogSender{Log: log}
	}
	// carriers holds a client for each carrier its switch turns on, and the
	// secret in that carrier's webhook path; a carrier off has neither.
	tokens, err := secret.New(cfg.Carrier.TokenKey)
	if err != nil {
		return nil, fmt.Errorf("CARRIER_TOKEN_KEY: %w", err)
	}
	carriers := shipping.Settings{Tokens: tokens, Clients: map[carrier.Carrier]carrier.Client{}, WebhookSecrets: map[carrier.Carrier]string{}}
	web, c := httpx.NewClient(carrierTimeout), cfg.Carrier
	for _, sw := range []struct {
		name      carrier.Carrier
		key, mode string
		live      carrier.Client
		webhook   string
	}{
		{carrier.GHTK, "CARRIER_GHTK", c.GHTKMode, carrier.GHTKClient{BaseURL: c.GHTKURL, PartnerToken: c.GHTKPartner, ClientSource: c.GHTKSource, HTTP: web}, c.GHTKWebhook},
		{carrier.GHN, "CARRIER_GHN", c.GHNMode, carrier.GHNClient{BaseURL: c.GHNURL, PartnerToken: c.GHNPartner, HTTP: web}, c.GHNWebhook},
	} {
		switch sw.mode {
		case "fake":
			if cfg.Env == config.EnvProd {
				return nil, fmt.Errorf("APP_ENV=prod with %s=fake; anyone could move shipments through the dev endpoint", sw.key)
			}
			// The fake's webhook is open to anyone who knows "dev", as its
			// dev endpoint is.
			carriers.Clients[sw.name], carriers.WebhookSecrets[sw.name] = carrier.Fake{Carrier: sw.name}, "dev"
		case "live":
			carriers.Clients[sw.name], carriers.WebhookSecrets[sw.name] = sw.live, sw.webhook
		case "off":
		default:
			return nil, fmt.Errorf("%s=%q: want live, fake or off", sw.key, sw.mode)
		}
	}
	payments, err := paymentGateway(cfg)
	if err != nil {
		return nil, err
	}
	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, postgres.MaxConns(cfg.DatabaseMaxConns),
		postgres.StatementTimeout(cfg.DatabaseStatementTimeout))
	if err != nil {
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	runCtx, stop := context.WithCancel(context.Background())
	a := &App{router: httpx.NewRouter(), pool: pool, adminURL: cfg.Restate.AdminURL, hub: stream.NewHub(stream.PGBell{DB: pool, Log: log}, stream.PGLog{DB: pool}, time.Minute, time.Now, log), relay: relay.New(pool, log), stop: stop}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.Close(context.Background()))
		}
	}()

	if err = checkMigrations(ctx, pool); err != nil {
		return nil, err
	}
	if a.geo, err = geoip.Open(cfg.GeoIPDB); err != nil {
		return nil, fmt.Errorf("GEOIP_DB: %w", err)
	}
	doc, err := api.Load()
	if err != nil {
		return nil, fmt.Errorf("load api spec: %w", err)
	}
	// SERVER_ROLE=api loads no model; all serves ai in this process.
	var engines *ai.Engines
	if cfg.Role.ServesAI() {
		if engines, err = a.loadAI(cfg.AI, o); err != nil {
			return nil, err
		}
	}

	a.health(log)
	in := ingress.NewClient(cfg.Restate.IngressURL, ingress.WithHttpClient(httpx.NewClient(0)))
	bus := events.NewBus(pool, in, cfg.Restate.ServicePrefix, time.Now, log)
	defs, agentm, prepare, err := mountModules(a.router, doc, pool, in, bus, a.hub, a.relay, cfg, o.hasher, sender, mailer, carriers, payments, engines, o.connectors, o.github, log)
	if err != nil {
		return nil, err
	}
	// Run follows the agent's turns and sends its jobs until Close.
	a.agent = agentm
	a.bg.Go(func() {
		if runErr := agentm.Run(runCtx); runErr != nil {
			log.ErrorContext(runCtx, "agent module stopped", "err", runErr)
		}
	})
	defs = append(defs, bus.Definition())
	if err = bus.Check(defs); err != nil {
		return nil, fmt.Errorf("check event subscriptions: %w", err)
	}
	// The validator matches only the mounted routes, so a dev route this
	// server does not mount answers as an unknown path.
	validate, err := httpx.ValidateRequests(doc, a.router.Routes(), log)
	if err != nil {
		return nil, fmt.Errorf("build request validator: %w", err)
	}
	limits, err := httpx.NewLimits(doc, time.Now, log)
	if err != nil {
		return nil, fmt.Errorf("read rate limits: %w", err)
	}
	if a.endpoint, err = startRestate(ctx, cfg.Restate, log, defs); err != nil {
		return nil, err
	}
	a.bg.Go(func() {
		if runErr := bus.Run(runCtx); runErr != nil {
			log.ErrorContext(runCtx, "event bus stopped", "err", runErr)
		}
	})
	a.bg.Go(func() {
		if runErr := a.hub.Run(runCtx); runErr != nil {
			log.ErrorContext(runCtx, "stream hub stopped", "err", runErr)
		}
	})
	a.bg.Go(func() { a.relay.Run(runCtx) })
	a.bg.Go(func() { prepare(runCtx) })
	contracts, err := postgres.NewContracts(pool, migrations.ContractFS, log)
	if err != nil {
		return nil, fmt.Errorf("contracts: %w", err)
	}
	a.bg.Go(func() { contracts.Run(runCtx) })

	// Trace is outermost, so a panic's 500 carries a trace id and gets its
	// access log line.
	cors := httpx.CORS(cfg.Console.Origin, "/v1/console/")
	docsCORS := httpx.DocsCORS(cfg.DocsOrigins)
	clientIP := httpx.ResolveClientIP(cfg.TrustedProxies)
	visitors := httpx.Visitors(a.geo, cfg.TrustedProxies, time.Now)
	// An agent's turn token passes the gate before the validator, so a
	// change it asks for is checked against the spec before it is held.
	gate := agentm.Gate(a.router.Route)
	a.Handler = httpx.Trace(log)(httpx.Recover(log)(clientIP(visitors(cors(docsCORS(limits.Middleware(a.router.Route)(gate(validate(a.router)))))))))
	agentm.SetRoot(a.Handler)
	return a, nil
}

type status struct {
	Status string `json:"status"`
}

// newAI builds a process of SERVER_ROLE=ai: module ai's models and its
// Restate service, and on HTTP only /healthz and /readyz. It opens no
// database and runs no other module.
func newAI(ctx context.Context, cfg config.Config, log *slog.Logger, o options) (_ *App, err error) {
	a := &App{router: httpx.NewRouter(), adminURL: cfg.Restate.AdminURL, stop: func() {}}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.Close(context.Background()))
		}
	}()
	engines, err := a.loadAI(cfg.AI, o)
	if err != nil {
		return nil, err
	}
	store, err := objectstore.New(cfg.ObjectStore)
	if err != nil {
		return nil, fmt.Errorf("object store: %w", err)
	}
	d := module.Deps{
		Router: a.router, Ingress: ingress.NewClient(cfg.Restate.IngressURL, ingress.WithHttpClient(httpx.NewClient(0))), ServicePrefix: cfg.Restate.ServicePrefix,
		Now: time.Now, Log: log,
	}
	aim := ai.Mount(d, ai.Settings{Engines: *engines, Objects: store, Config: cfg.AI})
	a.health(log)
	if a.endpoint, err = startRestate(ctx, cfg.Restate, log, aim.Services); err != nil {
		return nil, err
	}
	a.Handler = httpx.Trace(log)(httpx.Recover(log)(a.router))
	return a, nil
}

// loadAI loads module ai's models, or takes the engines of WithAIEngines,
// and keeps what releases them for Close.
func (a *App) loadAI(c config.AIConfig, o options) (*ai.Engines, error) {
	if o.ai != nil {
		return o.ai, nil
	}
	e, err := ai.Load(c)
	if err != nil {
		return nil, fmt.Errorf("module ai: %w", err)
	}
	a.closeAI = e.Close
	return &e, nil
}

// health registers the probes: /healthz says the process runs, /readyz
// that Postgres (when the process uses it) and Restate answer.
func (a *App) health(log *slog.Logger) {
	a.router.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.Respond(w, http.StatusOK, status{"ok"})
	})
	a.router.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if notReady := a.ready(r.Context()); notReady != nil {
			log.WarnContext(r.Context(), "not ready", "err", notReady)
			httpx.Respond(w, http.StatusServiceUnavailable, status{"unavailable"})
			return
		}
		httpx.Respond(w, http.StatusOK, status{"ok"})
	})
}

func checkMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	pending, err := postgres.Pending(ctx, pool, migrations.FS)
	if err != nil {
		return fmt.Errorf("check migrations: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}
	names := make([]string, len(pending))
	for i, m := range pending {
		names[i] = m.File()
	}
	return fmt.Errorf("migrations pending: %s; run go run ./cmd/migrate or make run", strings.Join(names, ", "))
}

// mountModules mounts every module and returns their Restate services, the
// agent module, whose turns and gate app runs, and what app prepares in the
// background. A module mounts after the
// modules whose services it takes; account's guards come first because they
// need only the auth keys. Module ai's service is among them when engines
// is not nil; the other modules call ai through Restate either way.
func mountModules(router *httpx.Router, doc *openapi3.T, pool *pgxpool.Pool, in *ingress.Client, bus *events.Bus, hub *stream.Hub, rel *relay.Relay,
	cfg config.Config, hasher consoledomain.Hasher, sender push.Sender, mailer email.Sender, carriers shipping.Settings,
	payments payment.Client, engines *ai.Engines, connectors *http.Client, github agent.GitHub, log *slog.Logger,
) ([]restate.ServiceDefinition, *agent.Mounted, func(context.Context), error) {
	d := module.Deps{
		Router: router, Pool: pool, Ingress: in, ServicePrefix: cfg.Restate.ServicePrefix,
		Events: bus, Now: time.Now, Log: log,
	}
	var err error
	if d.Protect, d.Identify, err = account.Guards(d, cfg.Auth, doc); err != nil {
		return nil, nil, nil, fmt.Errorf("account guards: %w", err)
	}
	store, err := objectstore.New(cfg.ObjectStore)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("object store: %w", err)
	}
	mediam := media.Mount(d, media.Settings{Store: store})
	// The website's pages are under its first origin, which IndexNow is
	// told of and mail links to.
	var website string
	if len(cfg.ObjectStore.UploadOrigins) > 0 {
		website = cfg.ObjectStore.UploadOrigins[0]
	}
	mail := mailview.Mailer{Email: mailer, Site: website}
	forget := &lateForgetter{}
	accountm := account.Mount(d,
		account.Settings{
			Keys: cfg.Auth, Phones: firebase.NewPhoneVerifier(cfg.Firebase, time.Now, log),
			Google: google.NewVerifier(cfg.Google, time.Now, log), Mail: mail,
			Quick: cfg.Env != config.EnvProd, Forget: forget,
		}, mediam.Service)
	accounts := accountm.Service
	consoleKeys, err := consolesvc.NewKeys(cfg.Console, hasher)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("console keys: %w", err)
	}
	aiClient := ai.Client(d)
	var aiServices []restate.ServiceDefinition
	if engines != nil {
		aiServices = ai.Mount(d, ai.Settings{Engines: *engines, Objects: store, Config: cfg.AI}).Services
	}
	// Every model call goes through Bifrost with its caller's key, which
	// the ring reads from Bifrost; module agent's reconciler writes them.
	gateway := bifrost.Admin{
		BaseURL: cfg.Gateway.URL, Username: cfg.Gateway.AdminUsername, Password: cfg.Gateway.AdminPassword,
		HTTP: httpx.NewClient(gatewayTimeout),
	}
	ring := bifrost.NewRing(gateway, time.Now)
	caller := func(name string, timeout time.Duration) bifrost.Caller {
		return bifrost.Caller{BaseURL: cfg.Gateway.URL, Name: name, Ring: ring, HTTP: httpx.NewClient(timeout)}
	}
	// An empty model turns its kind off: the modules get nil and write and
	// read no vectors of that kind.
	embedder := func(name string) embed.Model {
		if !cfg.Embed.TextOn() {
			return nil
		}
		return bifrost.Embedder{Caller: caller(name, cfg.Embed.Timeout), Dims: catalogdomain.TextDims}
	}
	var photos embed.Model
	if cfg.AI.EmbedOn() {
		photos = aisvc.Photos{AI: aiClient, Dims: catalogdomain.PhotoDims, Timeout: cfg.Embed.Timeout}
	}
	catalogm := catalog.Mount(d, catalog.Settings{
		Text:        embedder("server-embed-index"),
		Image:       photos,
		TextVersion: cfg.Embed.TextVersion, ImageVersion: cfg.Embed.ImageVersion, EmbedSlots: cfg.Embed.Slots,
		TextMin: cfg.Embed.TextMinSimilarity, PhotoMin: cfg.Embed.PhotoMinSimilarity,
		IndexNow: catalogsvc.IndexNowSettings{
			Key: cfg.IndexNowKey, Site: website, Client: indexnow.New(httpx.NewClient(30*time.Second), indexnow.Endpoint),
			Every: catalogsvc.IndexNowEvery,
		},
	}, accounts, mediam.Service)
	// shipping and chat reach deal through deals, set once deal is mounted,
	// since deal makes its shipments through shipping.
	deals := &lateDeals{}
	carriers.Deals, carriers.DealNotFound = deals, dealdomain.ErrShipmentNotFound
	shippingm := shipping.Mount(d, carriers, accounts)
	// A deal opens the pair's conversation and writes its moves there, so
	// chat mounts first.
	// Module deal mounts after chat and uses it; chat reads linked orders through deals once it is set.
	chatm := chat.Mount(d, chat.Settings{WebsiteOrigins: cfg.ObjectStore.UploadOrigins, Orders: func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]chatsvc.OrderRef, error) {
		return orderRefs(ctx, deals, ids)
	}}, accounts, catalogm.Service, mediam.Service)
	dealm := deal.Mount(d, deal.Settings{Shipping: shippingm.Service, PollEvery: cfg.Carrier.PollEvery},
		accounts, catalogm.Service, chatm.Service)
	deals.Service = dealm.Service
	erasureServices := erasure.Mount(d, accounts, dealm.Service)
	beacon.Mount(d)
	supportm := support.Mount(d, accounts, chatm.Service, dealm.Service, catalogm.Service)
	feedbackm := feedback.Mount(d, mediam.Service, accounts)
	markKey, keyErr := secret.Derive(cfg.Carrier.TokenKey, "scam-marks")
	if keyErr != nil {
		return nil, nil, nil, fmt.Errorf("scam marks key: %w", keyErr)
	}
	gate, gateErr := scamgate.New()
	if gateErr != nil {
		return nil, nil, nil, fmt.Errorf("load the scam gate: %w", gateErr)
	}
	trustm := trust.Mount(d, trust.Settings{
		Gate:       gate,
		Classifier: trust.LLMClassifier(bifrost.Chat{Caller: caller("server-trust", 0)}, "scam-check", cfg.Trust.CallTimeout, log),
		ScamChecks: cfg.Trust.ScamChecks, WebsiteOrigins: cfg.ObjectStore.UploadOrigins, MarkKey: markKey,
		TextMin: cfg.Embed.TextMinSimilarity, PhotoMin: cfg.Embed.PhotoMinSimilarity,
	}, accounts, catalogm.Service, dealm.Service, chatm.Service, mediam.Service)
	consolem := console.Mount(d, console.Settings{Keys: consoleKeys, Config: cfg.Console}, accounts, supportm.Service, feedbackm.Service, trustm.Service,
		catalogm.Service)
	paymentm := paymentmodule.Mount(d, payments, cfg.Payment.PublicURL, website)
	packages := make([]boostdomain.Package, len(cfg.Boost.Packages))
	for i, p := range cfg.Boost.Packages {
		packages[i] = boostdomain.PackageOf(p.Days, p.Price)
	}
	boostm := boost.Mount(d, boost.Settings{Packages: packages, Moderator: consolem.Moderator}, paymentm.Service, catalogm.Service, accounts)
	queries, readErr := reader.New()
	if readErr != nil {
		return nil, nil, nil, fmt.Errorf("query reader: %w", readErr)
	}
	discoverym := discovery.Mount(d, discovery.Settings{
		Reader:      queries,
		Text:        embedder("server-embed-search"),
		Image:       photos,
		TextVersion: cfg.Embed.TextVersion, ImageVersion: cfg.Embed.ImageVersion,
		TextMin: cfg.Embed.TextMinSimilarity, PhotoMin: cfg.Embed.PhotoMinSimilarity,
	}, catalogm.Service, mediam.Service, accounts)
	assistm := assist.Mount(d, assist.Settings{
		AI:      aiClient,
		Model:   bifrost.Chat{Caller: caller("server-assist", 0), Effort: cfg.Assist.LLMEffort},
		Relay:   rel,
		Text:    embedder("server-embed-search"),
		Image:   photos,
		TextMin: cfg.Embed.TextMinSimilarity, PhotoMin: cfg.Embed.PhotoMinSimilarity, CallTimeout: cfg.Assist.CallTimeout,
	}, accounts, mediam.Service, catalogm.Service, discoverym.Service)
	chototClient := chotot.Client{GatewayURL: cfg.Assist.ChototGatewayURL, CDNURL: cfg.Assist.ChototCDNURL, HTTP: httpx.NewClient(0)}
	chototm := chototmodule.Mount(d, chototmodule.Settings{Source: chototClient, CallTimeout: cfg.Assist.CallTimeout},
		accounts, catalogm.Service, mediam.Service, assistm.Service)
	updates := stream.PGLog{DB: pool}
	access := socketAccess{accounts: accounts, chats: chatm.Service}
	hub.KeepActive(access)
	router.Handle("GET /v1/ws", stream.SubprotocolToken(d.Protect(stream.Socket{
		Hub: hub, Updates: updates, Access: access,
		Verify: account.TokenVerifier(cfg.Auth), Origins: cfg.ObjectStore.UploadOrigins,
		Now: time.Now, Log: log,
	})))
	router.Handle("GET /v1/updates", d.Protect(stream.UpdatesHandler(updates, log)))
	if cfg.Env != config.EnvProd {
		router.Handle("POST /v1/dev/updates", d.Protect(stream.DevUpdateHandler(updates, log)))
	}
	notificationm := notification.Mount(d, notification.Settings{Push: sender, Mail: mail},
		accounts, catalogm.Service, dealm.Service, trustm.Service, chatm.Service, discoverym.Service, supportm.Service, feedbackm.Service,
		chototm.Service, boostm.Service)
	screen.Mount(d, accounts, catalogm.Service, dealm.Service, trustm.Service, discoverym.Service, chatm.Service, notificationm.Service,
		supportm.Service, shippingm.Service, chototm.Service, boostm.Service)
	// The agent's secrets are sealed with their own key, derived from
	// CARRIER_TOKEN_KEY, so neither box opens the other's values.
	secretsKey, keyErr := secret.Derive(cfg.Carrier.TokenKey, "agent-secrets")
	if keyErr != nil {
		return nil, nil, nil, fmt.Errorf("agent secrets key: %w", keyErr)
	}
	secrets, keyErr := secret.New(secretsKey)
	if keyErr != nil {
		return nil, nil, nil, fmt.Errorf("agent secrets key: %w", keyErr)
	}
	guardKey, keyErr := secret.Derive(cfg.Carrier.TokenKey, "agent-guard")
	if keyErr != nil {
		return nil, nil, nil, fmt.Errorf("agent guard key: %w", keyErr)
	}
	agentm, agentErr := agent.Mount(d, agent.Settings{
		Config: cfg.Agent, TextMin: cfg.Embed.TextMinSimilarity, PhotoMin: cfg.Embed.PhotoMinSimilarity,
		Gateway: gateway, Ring: ring, Doc: doc, Store: store, Secrets: secrets, GuardKey: guardKey, Connectors: connectors,
		GitHub: github,
	}, consolem.Moderator, consolem.Admin, consolem.Service, supportm.Service, accounts, catalogm.Service, dealm.Service, shippingm.Service, trustm.Service)
	if agentErr != nil {
		return nil, nil, nil, fmt.Errorf("agent: %w", agentErr)
	}
	forget.PersonalForgetter = agentm.Service
	monitoring.Mount(d, cfg.Monitoring, consolem.Admin)
	return slices.Concat(accountm.Services, erasureServices, mediam.Services, catalogm.Services, shippingm.Services, dealm.Services, discoverym.Services,
		chatm.Services, supportm.Services, feedbackm.Services, trustm.Services, notificationm.Services, assistm.Services, chototm.Services, aiServices,
		paymentm.Services, boostm.Services,
		agentm.Services), agentm, catalogm.Service.PrepareGuesses, nil
}

// paymentGateway is the gateway PAYMENT_SEPAY turns on; nil for off. The
// fake's page is under API_PUBLIC_URL.
func paymentGateway(cfg config.Config) (payment.Client, error) {
	p := cfg.Payment
	switch p.Mode {
	case "fake":
		if cfg.Env == config.EnvProd {
			return nil, errors.New("APP_ENV=prod with PAYMENT_SEPAY=fake; anyone could pay through the dev page")
		}
		return payment.Fake{PagesURL: p.PublicURL + "/v1/dev/payments"}, nil
	case "live":
		return payment.SePayClient{
			MerchantID: p.MerchantID, SecretKey: p.SecretKey, IPNKey: p.IPNKey, PayURL: p.PayURL, APIURL: p.APIURL,
			HTTP: httpx.NewClient(paymentTimeout),
		}, nil
	case "off":
		return nil, nil //nolint:nilnil // off is no gateway, not a missing one
	default:
		return nil, fmt.Errorf("PAYMENT_SEPAY=%q: want live, fake or off", p.Mode)
	}
}

func startRestate(ctx context.Context, cfg config.RestateConfig, log *slog.Logger, defs []restate.ServiceDefinition) (*restatex.Endpoint, error) {
	ep, err := restatex.Serve(ctx, cfg.ListenAddr, cfg.IdentityKey, defs...)
	if err != nil {
		return nil, fmt.Errorf("restate endpoint: %w", err)
	}
	if !cfg.Register {
		log.InfoContext(ctx, "restate endpoint served; registration is left to restate-operator", "addr", cfg.ListenAddr)
		return ep, nil
	}
	url := cfg.EndpointURL
	if url == "" {
		url = ep.URL()
	}
	if err := register(ctx, cfg.AdminURL, url, log); err != nil {
		return nil, errors.Join(err, ep.Close(context.Background()))
	}
	return ep, nil
}

// register retries for up to 30 s while the Restate server starts.
func register(ctx context.Context, adminURL, url string, log *slog.Logger) error {
	var err error
	for attempt := range 15 {
		if err = restatex.Register(ctx, adminURL, url); err == nil {
			return nil
		}
		log.WarnContext(ctx, "restate not reachable yet", "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("register restate endpoint: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("register restate endpoint: %w", err)
}

func (a *App) ready(ctx context.Context) error {
	if a.pool != nil {
		if err := a.pool.Ping(ctx); err != nil {
			return fmt.Errorf("ping postgres: %w", err)
		}
	}
	if err := restatex.Healthy(ctx, a.adminURL); err != nil {
		return fmt.Errorf("check restate: %w", err)
	}
	return nil
}

// CloseStreams ends every open WebSocket with 1001, and every read's event
// stream, so a server shutdown does not wait for them; the server's RegisterOnShutdown calls it.
func (a *App) CloseStreams() {
	if a.hub != nil {
		a.hub.Close()
	}
	if a.relay != nil {
		a.relay.Close()
	}
}

// Close ends the streams, stops the event bus, the stream hub, the agent
// module's runs and the Restate endpoint, then releases the models and closes
// the pool and the country database.
func (a *App) Close(ctx context.Context) error {
	a.CloseStreams()
	a.stop()
	a.bg.Wait()
	var err error
	if a.endpoint != nil {
		if cerr := a.endpoint.Close(ctx); cerr != nil {
			err = fmt.Errorf("stop restate endpoint: %w", cerr)
		}
	}
	if a.closeAI != nil {
		a.closeAI()
	}
	if a.pool != nil {
		a.pool.Close()
	}
	if cerr := a.geo.Close(); cerr != nil {
		err = errors.Join(err, cerr)
	}
	return err
}

// lateDeals is deal's service for the modules that mount before deal and
// call it only once requests come.
type lateDeals struct{ dealsvc.Service }

// lateForgetter is agent's PersonalForgetter for account, which mounts
// before agent and calls it only once requests come.
type lateForgetter struct{ accountsvc.PersonalForgetter }

// orderRefs reads orders for chat's link cards.
func orderRefs(ctx context.Context, deals dealsvc.Service, ids []uuid.UUID) (map[uuid.UUID]chatsvc.OrderRef, error) {
	out := make(map[uuid.UUID]chatsvc.OrderRef, len(ids))
	for _, id := range ids {
		o, ok, err := deals.Order(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read order %s: %w", id, err)
		}
		if ok {
			out[id] = chatsvc.OrderRef{BuyerID: o.BuyerID, SellerID: o.SellerID, ListingID: o.ListingID, Code: o.Code, Status: string(o.Status), Price: o.Price}
		}
	}
	return out, nil
}
