package domain_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/shopnexus/server/api"
	"github.com/shopnexus/server/internal/agent/domain"
)

// An admin's operation is in an admin's turn only, and only when the agent
// holds its capability. UC-MOD-13 E3.
func TestGrantsByRole(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	c, err := domain.NewCatalog(doc)
	if err != nil {
		t.Fatal(err)
	}
	names := func(ops []domain.Operation) []string {
		out := make([]string, 0, len(ops))
		for _, o := range ops {
			out = append(out, o.Name)
		}
		return out
	}
	health, ok := c.Operation("GET", "/v1/console/monitoring/health")
	if !ok || health.Role != domain.RoleAdmin {
		t.Fatalf("the health operation: %+v", health)
	}
	caps := []string{"monitoring.read", "tickets.read"}
	admin, moderator := names(c.Granted(caps, "admin")), names(c.Granted(caps, "moderator"))
	if !slices.Contains(admin, "getSystemHealth") || !slices.Contains(admin, "listTickets") {
		t.Errorf("an admin's turn: %v", admin)
	}
	if slices.Contains(moderator, "getSystemHealth") || !slices.Contains(moderator, "listTickets") {
		t.Errorf("a moderator's turn: %v", moderator)
	}
	if domain.Grants([]string{"tickets.read"}, "admin", health) {
		t.Error("granted without the capability")
	}
	// An approval checks both roles against the operation it names.
	if named, ok := c.Named("getSystemHealth"); !ok || named.Path != health.Path || !named.Allows("admin") || named.Allows("moderator") {
		t.Errorf("the health operation by name: %+v", named)
	}
	if tickets, ok := c.Named("listTickets"); !ok || !tickets.Allows("moderator") {
		t.Errorf("a moderator's operation by name: %+v", tickets)
	}
	if _, ok := c.Named("dropEverything"); ok {
		t.Error("an unknown operation by name")
	}
	if all := c.Operations(); len(all) <= len(admin) || slices.ContainsFunc(all, func(o domain.Operation) bool { return o.Name == domain.OperationsName }) {
		t.Errorf("every operation: %d", len(all))
	}
}

// Every operation reads as a tool to the runtime: one input object, its
// parameters then its body's fields, so no field is both; and every
// answer has a schema the runtime holds it to.
func TestCatalogAsTools(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	c, err := domain.NewCatalog(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range c.Operations() {
		if len(o.Output) == 0 {
			t.Errorf("%s answers no JSON schema", o.Name)
		}
		if o.Approval && string(o.Output) != string(domain.HeldOutput) {
			t.Errorf("%s is a change but answers %s", o.Name, o.Output)
		}
		if len(o.Body) == 0 {
			continue
		}
		var body struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(o.Body, &body); err != nil || body.Type != "object" || len(body.Properties) == 0 {
			t.Errorf("%s: body is not an object with properties: %s", o.Name, o.Body)
		}
		for _, p := range o.Parameters {
			if _, both := body.Properties[p.Name]; both {
				t.Errorf("%s: %s is a parameter and a body field", o.Name, p.Name)
			}
		}
	}
}

// fixtureSpec is a spec of one console read and one change, each with the
// extra line given, such as an x-background.
func fixtureSpec(t *testing.T, read, change string) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(`openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /v1/console/reports:
    get:
      operationId: listConsoleReports
      x-capability: reports.read
      ` + read + `
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {type: object}
    post:
      operationId: buildConsoleReport
      x-capability: reports.build
      ` + change + `
      responses:
        "202":
          description: held
`))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// A read marked x-background runs in the background; a change or any
// value but true is refused, since a change waits for a member.
func TestCatalogBackground(t *testing.T) {
	t.Parallel()
	c, err := domain.NewCatalog(fixtureSpec(t, "x-background: true", ""))
	if err != nil {
		t.Fatal(err)
	}
	if read, ok := c.Named("listReports"); !ok || !read.Background {
		t.Errorf("the marked read: %+v", read)
	}
	if change, ok := c.Named("buildReport"); !ok || change.Background {
		t.Errorf("the change: %+v", change)
	}
	plain, err := domain.NewCatalog(fixtureSpec(t, "", ""))
	if read, ok := plain.Named("listReports"); err != nil || !ok || read.Background {
		t.Errorf("an unmarked read: %+v %v", read, err)
	}
	for _, bad := range []struct{ read, change string }{
		{"x-background: yes-please", ""},
		{"x-background: false", ""},
		{"", "x-background: true"},
	} {
		if _, err := domain.NewCatalog(fixtureSpec(t, bad.read, bad.change)); err == nil {
			t.Errorf("read %q, change %q: no error", bad.read, bad.change)
		}
	}
}
