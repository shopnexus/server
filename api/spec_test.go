package api_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopnexus/server/api"
	"github.com/shopnexus/server/internal/platform/httpx"
)

func TestSpecValid(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Paths.Find("/healthz") == nil || doc.Paths.Find("/healthz").Get == nil {
		t.Fatal("/healthz GET missing after resolving $refs")
	}
}

func TestSpecHasTheCarrierRoutes(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	for path, ops := range map[string][]string{
		"/v1/carrier-accounts":                    {"GET"},
		"/v1/carrier-accounts/{carrier}":          {"PUT", "DELETE"},
		"/v1/carrier-accounts/{carrier}/pickups":  {"GET"},
		"/v1/shipments/quote":                     {"GET"},
		"/v1/carriers/{carrier}/webhook/{secret}": {"POST"},
	} {
		item := doc.Paths.Find(path)
		if item == nil {
			t.Errorf("%s missing", path)
			continue
		}
		for _, op := range ops {
			if item.GetOperation(op) == nil {
				t.Errorf("%s %s missing", op, path)
			}
		}
	}
	draft := doc.Paths.Find("/v1/orders/{order_id}/shipment").Post.RequestBody.Value.Content.Get("application/json").Schema.Value
	if _, ok := draft.Properties["pickup_from"]; !ok || !slices.Contains(draft.Required, "carrier") {
		t.Error("the shipment draft lacks pickup_from or does not require carrier")
	}
	if _, ok := draft.Properties["mode"]; ok {
		t.Error("the shipment draft still takes a mode")
	}
}

// The listing endpoints take ListingInput; ListingDraft is the draft
// resource, which ListingDraftInput writes.
func TestSpecHasTheSupportRoutes(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	for path, ops := range map[string][]string{
		"/v1/support/tickets":                       {"GET", "POST"},
		"/v1/support/summary":                       {"GET"},
		"/v1/support/orders/{order_id}/ticket":      {"GET"},
		"/v1/console/support/tickets":               {"GET"},
		"/v1/console/support/tickets/{id}":          {"GET"},
		"/v1/console/support/tickets/{id}/messages": {"GET"},
		"/v1/console/support/tickets/{id}/replies":  {"POST"},
		"/v1/console/support/tickets/{id}/resolve":  {"POST"},
		"/v1/console/support/tickets/{id}/reopen":   {"POST"},
		"/v1/console/support/summary":               {"GET"},
	} {
		item := doc.Paths.Find(path)
		if item == nil {
			t.Errorf("%s missing", path)
			continue
		}
		for _, op := range ops {
			if item.GetOperation(op) == nil {
				t.Errorf("%s %s missing", op, path)
			}
		}
	}
	draft := doc.Paths.Find("/v1/conversations/{id}/messages").Post.RequestBody.Value.Content.Get("application/json").Schema.Value
	if draft.Properties["reply_to"] == nil {
		t.Error("MessageDraft needs reply_to")
	}
	message := doc.Paths.Find("/v1/conversations/{id}/messages").Post.Responses.Status(201).Value.Content.Get("application/json").Schema.Value
	if message.Properties["reply_to"] == nil {
		t.Error("Message needs reply_to")
	}
}

// Feedback is its own module since 2026-11-24, not a support ticket.
func TestSpecHasTheFeedbackRoutes(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	for path, ops := range map[string][]string{
		"/v1/feedback":                      {"GET", "POST"},
		"/v1/console/feedback":              {"GET"},
		"/v1/console/feedback/{id}/status":  {"POST"},
		"/v1/console/feedback/{id}/reply":   {"POST"},
		"/v1/console/feedback/{id}/heart":   {"PUT", "DELETE"},
		"/v1/console/feedback/{id}/same-as": {"POST"},
	} {
		item := doc.Paths.Find(path)
		if item == nil {
			t.Errorf("%s missing", path)
			continue
		}
		for _, op := range ops {
			if item.GetOperation(op) == nil {
				t.Errorf("%s %s missing", op, path)
			}
		}
	}
	if t.Failed() {
		return
	}
	draft := doc.Paths.Find("/v1/feedback").Post.RequestBody.Value.Content.Get("application/json").Schema.Value
	if draft.AdditionalProperties.Has == nil || *draft.AdditionalProperties.Has || !slices.Equal(draft.Required, []string{"contact"}) {
		t.Errorf("FeedbackDraft: closed, contact required; got %v %v", draft.AdditionalProperties.Has, draft.Required)
	}
}

func TestListingSchemaNames(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, method, want string }{
		{"/v1/listings", "POST", "#/ListingInput"},
		{"/v1/listings/{id}", "PUT", "#/ListingInput"},
		{"/v1/listing-drafts/{id}", "PUT", "#/ListingDraftInput"},
	} {
		item := doc.Paths.Find(c.path)
		if item == nil || item.GetOperation(c.method) == nil {
			t.Errorf("%s %s is not in the spec", c.method, c.path)
			continue
		}
		ref := item.GetOperation(c.method).RequestBody.Value.Content.Get("application/json").Schema.Ref
		if !strings.HasSuffix(ref, c.want) {
			t.Errorf("%s %s takes %s, want %s", c.method, c.path, ref, c.want)
		}
	}
	if t.Failed() {
		return
	}
	got := doc.Paths.Find("/v1/listing-drafts/{id}").Put.Responses.Status(200).Value.Content.Get("application/json").Schema.Ref
	if !strings.HasSuffix(got, "#/ListingDraft") {
		t.Errorf("PUT /v1/listing-drafts/{id} answers %s", got)
	}
}

// An operation names the use cases it serves in x-uc, by their IDs in the
// docs repository's registry/requirements.yaml. `make trace` in the
// umbrella repository checks that the IDs exist; this checks their form.
func TestSpecUseCaseIDs(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`^UC-[A-Z]+-\d{2}$`)
	tagged := 0
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			raw, ok := op.Extensions["x-uc"]
			if !ok {
				continue
			}
			tagged++
			ucs, ok := raw.([]any)
			if !ok || len(ucs) == 0 {
				t.Errorf("%s %s: x-uc is not a list of IDs: %v", method, path, raw)
				continue
			}
			for _, uc := range ucs {
				if s, isString := uc.(string); !isString || !id.MatchString(s) {
					t.Errorf("%s %s: x-uc %v is not a UC ID", method, path, uc)
				}
			}
		}
	}
	if tagged == 0 {
		t.Error("no operation has x-uc")
	}
}

// x-capability says which agents may call a console operation: none (no
// agent), turn (any agent's turn) or the capability an agent must hold. A
// new console operation must pick one, so an agent never gains an
// operation by accident; no other operation takes one, since an agent's
// token reaches console operations only.
func TestSpecCapabilities(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	form := regexp.MustCompile(`^(none|turn|[a-z]+\.[a-z]+)$`)
	granted := 0
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			raw, ok := op.Extensions["x-capability"]
			console := strings.HasPrefix(path, "/v1/console/")
			switch {
			case !console && ok:
				t.Errorf("%s %s: x-capability outside /v1/console/", method, path)
			case console && !ok:
				t.Errorf("%s %s: no x-capability", method, path)
			case console:
				c, isString := raw.(string)
				if !isString || !form.MatchString(c) {
					t.Errorf("%s %s: x-capability %v is not none, turn or area.verb", method, path, raw)
				}
				if c != "none" && c != "turn" {
					granted++
				}
			default:
			}
		}
	}
	if granted == 0 {
		t.Error("no operation is granted by a capability")
	}
}

// x-role: admin marks a console operation only an admin may call, so an
// agent's turn for a moderator leaves it out. It goes with "Admins only."
// in the summary, which the agent reads, and with the 403 the guard
// answers; no other role is named, since every member may call the rest.
func TestSpecRoles(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	admins := 0
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			raw, ok := op.Extensions["x-role"]
			says := strings.Contains(op.Summary, "Admins only")
			switch {
			case ok && (raw != "admin" || !strings.HasPrefix(path, "/v1/console/")):
				t.Errorf("%s %s: x-role %v is not admin on a console operation", method, path, raw)
			case ok != says:
				t.Errorf("%s %s: x-role %v but the summary says Admins only: %v", method, path, raw, says)
			case ok && op.Responses.Status(http.StatusForbidden) == nil:
				t.Errorf("%s %s: x-role admin without a 403", method, path)
			case ok:
				admins++
			default:
			}
		}
	}
	if admins == 0 {
		t.Error("no operation is for admins only")
	}
}

// granted says whether an x-capability gives the operation to an agent.
func granted(capability any) bool {
	c, ok := capability.(string)
	return ok && c != "" && c != "none"
}

// x-background: true marks a console read an agent calls in the background:
// the call returns at once and its answer comes after the agent's answer,
// for a slow read the answer does not need. A change never is one, since
// it waits for a member's approval.
func TestSpecBackground(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			raw, ok := op.Extensions["x-background"]
			on, isBool := raw.(bool)
			switch {
			case !ok:
			case !isBool || !on:
				t.Errorf("%s %s: x-background %v is not true", method, path, raw)
			case method != http.MethodGet || !strings.HasPrefix(path, "/v1/console/") || !granted(op.Extensions["x-capability"]):
				t.Errorf("%s %s: x-background on an operation no agent reads", method, path)
			default:
			}
		}
	}
}

// x-rate-limit names a tier of httpx. An exempt operation counts nothing,
// so adding one means adding it here too.
func TestSpecRateLimitTiers(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := httpx.NewLimits(doc, time.Now, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	exempt := []string{"getHealthz", "getReadyz", "carrierWebhook", "authorizeConsoleDashboard", "sepayNotify"}
	var got []string
	for _, op := range httpx.Operations(doc) {
		if op.Extensions["x-rate-limit"] == httpx.Exempt.Name {
			got = append(got, op.OperationID)
		}
	}
	slices.Sort(got)
	slices.Sort(exempt)
	if !slices.Equal(got, exempt) {
		t.Errorf("exempt operations %v, want %v", got, exempt)
	}
}

// An operation has one tag of x-tagGroups, its section in the reference.
// internal and websocket are the one list of routes the app's generated
// client leaves out: internal on the console, the dev routes, the
// dashboard callback, the carrier webhook, the payment pages and SePay's
// IPN, the health checks and the website's sitemap, websocket on /v1/ws, and neither on any other
// operation.
func TestSpecTags(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	var groups []struct {
		Tags []string `json:"tags"`
	}
	raw, err := json.Marshal(doc.Extensions["x-tagGroups"])
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &groups); err != nil {
		t.Fatal(err)
	}
	sections := map[string]bool{}
	for _, g := range groups {
		for _, tag := range g.Tags {
			sections[tag] = true
		}
	}
	if len(sections) == 0 {
		t.Fatal("x-tagGroups names no tag")
	}
	internal := []string{
		"/_dashboard/callback", "/v1/carriers/{carrier}/webhook/{secret}", "/v1/payments/{id}/checkout", "/v1/payments/{id}/return",
		"/v1/payments/sepay/ipn",
		"/healthz", "/readyz",
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			inSection := 0
			for _, tag := range op.Tags {
				if doc.Tags.Get(tag) == nil {
					t.Errorf("%s %s: tag %s is not declared", method, path, tag)
				}
				if sections[tag] {
					inSection++
				} else if tag != "internal" && tag != "websocket" {
					t.Errorf("%s %s: tag %s is in no group of x-tagGroups", method, path, tag)
				}
			}
			if inSection != 1 {
				t.Errorf("%s %s: %d tags of x-tagGroups, want 1", method, path, inSection)
			}
			var want []string
			switch {
			case strings.HasPrefix(path, "/v1/console/"), strings.HasPrefix(path, "/v1/dev/"), strings.HasPrefix(path, "/v1/sitemap"),
				slices.Contains(internal, path):
				want = []string{"internal"}
			case path == "/v1/ws":
				want = []string{"websocket"}
			default:
			}
			got := slices.DeleteFunc(slices.Clone(op.Tags), func(tag string) bool { return tag != "internal" && tag != "websocket" })
			if !slices.Equal(got, want) {
				t.Errorf("%s %s: tagged %v of internal and websocket, want %v", method, path, got, want)
			}
		}
	}
	for _, path := range append(internal, "/v1/ws") {
		if doc.Paths.Find(path) == nil {
			t.Errorf("%s is not in the spec", path)
		}
	}
}

// x-quick-account: refused marks an operation a quick account may not
// call, because it costs money; its 403 names quick_account.
func TestSpecQuickAccountRefusals(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, op := range httpx.Operations(doc) {
		raw, ok := op.Extensions["x-quick-account"]
		if !ok {
			continue
		}
		forbidden := op.Responses.Status(http.StatusForbidden)
		switch {
		case raw != "refused":
			t.Errorf("%s: x-quick-account %v is not refused", op.OperationID, raw)
		case forbidden == nil || forbidden.Value == nil || forbidden.Value.Description == nil ||
			!strings.Contains(*forbidden.Value.Description, "(quick_account)"):
			t.Errorf("%s: x-quick-account without a 403 naming quick_account", op.OperationID)
		default:
			refused++
		}
	}
	if refused == 0 {
		t.Error("no operation refuses quick accounts")
	}
}
