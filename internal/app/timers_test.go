package app

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/api"
	consoledomain "github.com/shopnexus/server/internal/console/domain"
	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/httpx"
	"github.com/shopnexus/server/internal/platform/relay"
	"github.com/shopnexus/server/internal/platform/secret"
	"github.com/shopnexus/server/internal/platform/stream"
	"github.com/shopnexus/server/internal/provider/carrier"
	"github.com/shopnexus/server/internal/provider/email"
	"github.com/shopnexus/server/internal/provider/payment"
	"github.com/shopnexus/server/internal/provider/push"
	"github.com/shopnexus/server/internal/shipping"
)

//go:embed testdata/timers.txt
var timers string

// TestTimers holds the handlers that delayed sends name to
// testdata/timers.txt. A send waits in Restate for up to days and then runs
// on the newest server, so a handler renamed or an input field changed
// strands the sends already waiting. It needs no stack: CI runs it.
func TestTimers(t *testing.T) {
	t.Parallel()
	served := servedHandlers(t)

	listed := map[string]string{}
	for line := range strings.Lines(timers) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, input, _ := strings.Cut(line, " ")
		listed[name] = input
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		input, ok := served[name]
		switch {
		case !ok:
			t.Errorf("%s is gone, and sends to it may still wait: keep it until its longest delay has passed since the last build that sends to it, then delete its line in testdata/timers.txt", name)
		case input != listed[name]:
			t.Errorf("the input of %s changed, and sends of the old one may still wait:\n  was %s\n  is  %s\na new field is safe when the handler works without it: update the line in testdata/timers.txt; for any other change add a new handler", name, listed[name], input)
		default:
		}
	}
	for _, name := range delayedHandlers(t, served) {
		if _, ok := listed[name]; !ok {
			t.Errorf("a delayed send names %s: add this line to testdata/timers.txt\n%s %s", name, name, served[name])
		}
	}
}

// servedHandlers mounts every module on a pool that never connects, and
// returns each handler, as Service/Handler, with its input's JSON shape.
func servedHandlers(t *testing.T) map[string]string {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://none@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Auth:    config.NewAuthKeys(),
		Console: config.ConsoleConfig{Key: config.NewConsoleKey(), Origin: "http://console.test"},
		ObjectStore: config.ObjectStoreConfig{
			Endpoint: "http://127.0.0.1:1", PublicEndpoint: "http://127.0.0.1:1", Region: "none", AccessKey: "none", SecretKey: "none",
			Bucket: "none", PublicURL: "http://127.0.0.1:1",
		},
		Carrier: config.CarrierConfig{TokenKey: config.NewConsoleKey(), PollEvery: time.Hour},
	}
	tokens, err := secret.New(cfg.Carrier.TokenKey)
	if err != nil {
		t.Fatal(err)
	}
	in, log := ingress.NewClient("http://127.0.0.1:1"), discard()
	bus := events.NewBus(pool, in, "", time.Now, log)
	hub := stream.NewHub(stream.PGBell{DB: pool, Log: log}, stream.PGLog{DB: pool}, time.Minute, time.Now, log)
	defs, _, _, err := mountModules(httpx.NewRouter(), doc, pool, in, bus, hub, relay.New(pool, log), cfg, consoledomain.Fast,
		push.LogSender{Log: log}, email.LogSender{Log: log},
		shipping.Settings{Tokens: tokens, Clients: map[carrier.Carrier]carrier.Client{}, WebhookSecrets: map[carrier.Carrier]string{}},
		payment.Fake{}, nil, http.DefaultClient, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]string{}
	for _, d := range append(defs, bus.Definition()) {
		for name, h := range d.Handlers() {
			served[d.Name()+"/"+name] = inputShape(t, h.InputPayload().JsonSchema)
		}
	}
	return served
}

// jsonSchema is the part of a JSON schema inputShape reads.
type jsonSchema struct {
	Ref        string                `json:"$ref"`
	Defs       map[string]jsonSchema `json:"$defs"`
	Type       string                `json:"type"`
	Format     string                `json:"format"`
	Properties map[string]jsonSchema `json:"properties"`
	Items      *jsonSchema           `json:"items"`
	MinItems   int                   `json:"minItems"` //nolint:tagliatelle // JSON Schema names it.
	MaxItems   int                   `json:"maxItems"` //nolint:tagliatelle // JSON Schema names it.
}

// inputShape writes a JSON schema as its types and field names alone.
func inputShape(t *testing.T, schema any) string {
	t.Helper()
	if schema == nil {
		return "nothing"
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	// true, the schema of any JSON, is no object.
	if string(raw) == "true" {
		return "any"
	}
	var root jsonSchema
	if err = json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("schema %s: %v", raw, err)
	}
	return root.shape(root.Defs, 0)
}

// shape follows references into defs, a few levels deep for a type that
// holds itself.
func (s jsonSchema) shape(defs map[string]jsonSchema, depth int) string {
	switch {
	case s.Ref != "" && depth < 8:
		return defs[strings.TrimPrefix(s.Ref, "#/$defs/")].shape(defs, depth+1)
	case len(s.Properties) > 0:
		fields := make([]string, 0, len(s.Properties))
		for _, k := range slices.Sorted(maps.Keys(s.Properties)) {
			fields = append(fields, k+":"+s.Properties[k].shape(defs, depth+1))
		}
		return "{" + strings.Join(fields, ",") + "}"
	// The schema shows a UUID as the 16 bytes it is in Go; its JSON is text.
	case s.MinItems == 16 && s.MaxItems == 16:
		return "uuid"
	case s.Items != nil:
		return "[" + s.Items.shape(defs, depth+1) + "]"
	default:
		return cmp.Or(s.Format, s.Type, "any")
	}
}

// delayedHandlers returns the served handlers the code may send to with
// restate.WithDelay. A send's service is not always spelled where it is
// sent, so every service of the sending module that has a handler of the
// send's name counts, and every module's when the sender's has none.
func delayedHandlers(t *testing.T, served map[string]string) []string {
	t.Helper()
	const root = "../.."
	fset := token.NewFileSet()
	texts := map[string][]byte{}              // each module's string literals
	sends := map[string]map[string]struct{}{} // module → names of the handlers it sends to with a delay
	for _, dir := range []string{"internal", "cmd"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return fmt.Errorf("walk: %w", err)
			}
			module := strings.Split(filepath.ToSlash(rel), "/")[1]
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return fmt.Errorf("parse: %w", err)
			}
			for _, d := range file.Decls {
				names, delayed := sentIn(d)
				if delayed && len(names) == 0 {
					t.Errorf("%s: a delayed send whose handler this test cannot read; name it as a string where it is sent", fset.Position(d.Pos()))
				}
				if delayed {
					if sends[module] == nil {
						sends[module] = map[string]struct{}{}
					}
					for _, n := range names {
						sends[module][n] = struct{}{}
					}
				}
				ast.Inspect(d, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						texts[module] = append(append(texts[module], lit.Value...), '\n')
					}
					return true
				})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	found := map[string]struct{}{}
	for module, handlers := range sends {
		for h := range handlers {
			var own, all []string
			for name := range served {
				service, handler, _ := strings.Cut(name, "/")
				if handler != h {
					continue
				}
				all = append(all, name)
				if bytes.Contains(texts[module], []byte(strconv.Quote(service))) {
					own = append(own, name)
				}
			}
			if len(own) == 0 {
				own = all
			}
			if len(own) == 0 {
				t.Errorf("module %s sends to %s with a delay, which no service has", module, h)
			}
			for _, name := range own {
				found[name] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// sentIn reports whether d sends with a delay, and the handlers named by
// the sends it makes; a function that also sends at once has those too.
func sentIn(d ast.Decl) (names []string, delayed bool) {
	ast.Inspect(d, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := call.Fun
		if generic, isGeneric := fun.(*ast.IndexExpr); isGeneric {
			fun = generic.X
		}
		sel, ok := fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "WithDelay":
			delayed = true
		case "ServiceSend", "ObjectSend", "WorkflowSend":
			if lit, isLit := call.Args[len(call.Args)-1].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
				if name, err := strconv.Unquote(lit.Value); err == nil {
					names = append(names, name)
				}
			}
		default:
		}
		return true
	})
	return names, delayed
}
