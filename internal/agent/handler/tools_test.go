package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/den-agent/den/agent"
	denapi "github.com/den-agent/den/api"

	"github.com/shopnexus/server/api"
	"github.com/shopnexus/server/internal/agent/domain"
)

// Every operation an agent may be given becomes a tool whose schemas
// compile.
func TestEveryOperationIsATool(t *testing.T) {
	t.Parallel()
	doc, err := api.Load()
	if err != nil {
		t.Fatal(err)
	}
	c, err := domain.NewCatalog(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range c.Operations() {
		spec, _, err := toolOf(op)
		if err != nil {
			t.Errorf("%s: %v", op.Name, err)
			continue
		}
		if _, err := agent.CompileSchema(op.Name, spec.InputSchema); err != nil {
			t.Errorf("%s: input schema: %v", op.Name, err)
		}
		if len(spec.OutputSchema) > 0 {
			if _, err := agent.CompileSchema(op.Name, spec.OutputSchema); err != nil {
				t.Errorf("%s: output schema: %v", op.Name, err)
			}
		}
	}
}

var suspend = domain.Operation{
	Name: "suspendAccount", Method: http.MethodPost, Path: "/v1/console/accounts/{id}/suspend", Summary: "Suspend an account.", Approval: true,
	Parameters: []domain.Parameter{
		{Name: "id", In: "path", Required: true, Schema: json.RawMessage(`{"type":"string"}`)},
		{Name: "notify", In: "query", Schema: json.RawMessage(`{"type":"boolean"}`), Description: "Tell the owner."},
	},
	Body: json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"},"days":{"type":"integer"}},"required":["reason"],"additionalProperties":false}`),
}

// A tool's input is one object, parameters first, and its call is the
// operation's request.
func TestToolOf(t *testing.T) {
	t.Parallel()
	spec, call, err := toolOf(suspend)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"object","properties":{"id":{"type":"string"},"notify":{"description":"Tell the owner.","type":"boolean"},"reason":{"type":"string"},"days":{"type":"integer"}},"required":["id","reason"],"additionalProperties":false}`
	if string(spec.InputSchema) != want {
		t.Fatalf("spec %s", spec.InputSchema)
	}
	method, target, body, err := call.request(json.RawMessage(`{"id":"a b","notify":true,"reason":"spam"}`))
	if err != nil || method != "POST" || target != "/v1/console/accounts/a%20b/suspend?notify=true" || string(body) != `{"reason":"spam"}` {
		t.Fatalf("%s %s %s %v", method, target, body, err)
	}
	if _, _, _, err = call.request(json.RawMessage(`{"id":"..","reason":"x"}`)); err == nil {
		t.Fatal("a path of .. accepted")
	}
	// A read marked x-background is a background tool.
	if spec.Background {
		t.Fatal("an unmarked change in the background")
	}
	read := domain.Operation{Name: "listReports", Method: http.MethodGet, Path: "/v1/console/reports", Background: true}
	if spec, _, err = toolOf(read); err != nil || !spec.Background {
		t.Fatalf("a background read %+v %v", spec, err)
	}
}

// A call goes through the server's whole handler as the turn's own
// request: with its token, the console's header and the mark the gate
// looks for. A 202 is pending, and a refusal reads as its status line and
// body.
func TestCallTool(t *testing.T) {
	t.Parallel()
	h := New(nil, slog.New(slog.DiscardHandler))
	var root http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer snt_x" || r.Header.Get("X-Requested-With") != "shopnexus-console" || !fromTool(r.Context()) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/console/accounts/shipped/suspend" {
			http.Error(w, `{"code":"ORDER_STATE"}`, http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(append([]byte(`{"approval_id":"1","status":"pending","body":`), append(body, '}')...))
	})
	h.SetRoot(root)
	if src := h.Tools([]domain.Operation{suspend}, "snt_x", nil); src.Name() != ToolSource {
		t.Fatalf("source %s", src.Name())
	}
	res, err := h.callTool(t.Context(), "snt_x", mustCall(t), json.RawMessage(`{"id":"a1","reason":"spam"}`), nil)
	if err != nil || !res.Awaiting || res.Pending || string(res.JSON) != `{"approval_id":"1","status":"pending","body":{"reason":"spam"}}` {
		t.Fatalf("result %+v %v", res, err)
	}
	// The guard sees the answer; an awaiting one names no secrets.
	hide := func(_ context.Context, out []byte, give bool) ([]byte, []denapi.Secret, error) {
		if give {
			return nil, nil, errors.New("gave secrets to an awaiting result")
		}
		return bytes.ReplaceAll(out, []byte("spam"), []byte("[hidden: EMAIL_1]")), nil, nil
	}
	res, err = h.callTool(t.Context(), "snt_x", mustCall(t), json.RawMessage(`{"id":"a1","reason":"spam"}`), hide)
	if err != nil || string(res.JSON) != `{"approval_id":"1","status":"pending","body":{"reason":"[hidden: EMAIL_1]"}}` {
		t.Fatalf("hidden result %+v %v", res, err)
	}
	if _, err := h.callTool(t.Context(), "snt_x", mustCall(t), json.RawMessage(`{"id":"shipped","reason":"spam"}`), nil); err == nil || err.Error() != `409 Conflict: {"code":"ORDER_STATE"}` {
		t.Fatalf("error %v", err)
	}
	// An error's body is hidden too, with no secrets.
	hideError := func(_ context.Context, out []byte, give bool) ([]byte, []denapi.Secret, error) {
		if give {
			return nil, nil, errors.New("gave secrets to an error")
		}
		return bytes.ReplaceAll(out, []byte("ORDER_STATE"), []byte("[hidden: PHONE_1]")), nil, nil
	}
	if _, err := h.callTool(t.Context(), "snt_x", mustCall(t), json.RawMessage(`{"id":"shipped","reason":"spam"}`), hideError); err == nil || err.Error() != `409 Conflict: {"code":"[hidden: PHONE_1]"}` {
		t.Fatalf("hidden error %v", err)
	}
}

func mustCall(t *testing.T) opCall {
	t.Helper()
	_, c, err := toolOf(suspend)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
