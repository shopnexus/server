package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/den-agent/den/client"
	"github.com/den-agent/den/source"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/service"
)

// ToolSource is the command an agent's turn runs the console API with in
// its sandbox: shopnexus listTickets status=open.
const ToolSource = domain.ToolSource

// toolKey marks a request that one of a turn's tools makes. The gate takes
// a turn token only on such a request, so a token is no credential from
// outside the process.
type toolKey struct{}

func fromTool(ctx context.Context) bool {
	v, ok := ctx.Value(toolKey{}).(bool)
	return ok && v
}

// toolCall is the tool call a request of a turn's tool makes, which an
// approval keeps so its decision reaches the agent as that call's outcome.
type toolCall struct {
	id    string
	input json.RawMessage
}

type toolCallKey struct{}

func callFrom(ctx context.Context) toolCall {
	if c, ok := ctx.Value(toolCallKey{}).(toolCall); ok {
		return c
	}
	return toolCall{}
}

// Tools returns a turn's tools: one per operation in ops, whose handler
// makes the operation's request through the server's whole handler with
// the turn's token. The gate then treats it as it treats any call of the
// turn: the agent's capabilities and the member's role, the request
// validator, the console's guard, an approval for a change, and the call's
// record. hide, if set, hides the personal data in what they answer.
func (h *Handler) Tools(ops []domain.Operation, token string, hide service.HideResult) *client.Source {
	tools := make([]client.Tool, 0, len(ops))
	for i := range ops {
		op := &ops[i]
		spec, call, err := toolOf(*op)
		if err != nil {
			h.log.Error("agent: an operation as a tool", "operation", op.Name, "err", err)
			continue
		}
		// A read is offered to the turn's helpers too; they get no tool that changes something.
		spec.ReadOnly = !op.Approval
		tools = append(tools, client.Tool{Spec: spec, Run: func(ctx context.Context, input json.RawMessage) (client.Result, error) {
			return h.callTool(ctx, token, call, input, hide)
		}})
	}
	return client.NewSource(ToolSource, tools...)
}

// opCall is how a tool's input becomes its operation's request.
type opCall struct {
	op     domain.Operation
	params map[string]domain.Parameter
	merged bool // the body's fields are the input's, beside the parameters
}

// toolOf makes a tool of op with one input object: its path and query
// parameters first, then the body's fields, or the body as the field
// "body" when it is not an object.
func toolOf(op domain.Operation) (source.Tool, opCall, error) {
	c := opCall{op: op, params: map[string]domain.Parameter{}}
	var props []prop
	var required []string
	closed := true
	for _, p := range op.Parameters {
		if p.In != "path" && p.In != "query" {
			return source.Tool{}, opCall{}, fmt.Errorf("parameter %s is in %s, not path or query", p.Name, p.In)
		}
		c.params[p.Name] = p
		props = append(props, prop{p.Name, described(p.Schema, p.Description)})
		if p.Required || p.In == "path" {
			required = append(required, p.Name)
		}
	}
	if len(bytes.TrimSpace(op.Body)) > 0 {
		var body struct {
			Type                 string          `json:"type"`
			Properties           json.RawMessage `json:"properties"`
			Required             []string        `json:"required"`
			AdditionalProperties *bool           `json:"additionalProperties"` //nolint:tagliatelle // JSON Schema's name
		}
		_ = json.Unmarshal(op.Body, &body) // a body that is not an object has none of these
		fields, err := ordered(body.Properties)
		if err != nil {
			return source.Tool{}, opCall{}, fmt.Errorf("body: %w", err)
		}
		if body.Type == "object" && len(fields) > 0 {
			c.merged = true
			for _, f := range fields {
				if _, taken := c.params[f.name]; taken {
					return source.Tool{}, opCall{}, fmt.Errorf("%s is both a parameter and a body field", f.name)
				}
				props = append(props, f)
			}
			required = append(required, body.Required...)
			closed = body.AdditionalProperties != nil && !*body.AdditionalProperties
		} else {
			if _, taken := c.params["body"]; taken {
				return source.Tool{}, opCall{}, errors.New("body is both a parameter and the body")
			}
			props = append(props, prop{"body", op.Body})
			required = append(required, "body")
		}
	}
	return source.Tool{
		Name: op.Name, Summary: op.Summary, Description: op.Description,
		InputSchema: objectSchema(props, required, closed), OutputSchema: op.Output, Background: op.Background,
	}, c, nil
}

// callTool makes a call's request through the server's whole handler. A
// 202 is a change held for approval: an awaiting result, which tells the
// model a person must decide and it has not run; the decision comes later
// as the call's outcome (Decisions). Any status outside
// 2xx is an error the model reads as the status line and the body, which
// usually says why: 409 Conflict: {"message":"order is in state shipped"}.
func (h *Handler) callTool(ctx context.Context, token string, c opCall, input json.RawMessage, hide service.HideResult) (client.Result, error) {
	root := h.root.Load()
	if root == nil {
		return client.Result{}, errNoRoot
	}
	method, target, body, err := c.request(input)
	if err != nil {
		return client.Result{}, err
	}
	ctx = context.WithValue(ctx, toolCallKey{}, toolCall{id: client.CallOf(ctx).ID, input: input})
	r, err := http.NewRequestWithContext(context.WithValue(ctx, toolKey{}, true), method, target, bytes.NewReader(body))
	if err != nil {
		return client.Result{}, err
	}
	r.RemoteAddr = "127.0.0.1:0"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Requested-With", "shopnexus-console") // the console API's CSRF header
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	(*root).ServeHTTP(rec, r)
	answer := bytes.TrimSpace(rec.body.Bytes())
	if rec.status < 200 || rec.status > 299 {
		status := strings.TrimSpace(fmt.Sprintf("%d %s", rec.status, http.StatusText(rec.status)))
		if len(answer) == 0 {
			return client.Result{}, errors.New(status)
		}
		if hide != nil {
			// An error gives no secrets: the runtime takes none with it.
			if answer, _, err = hide(ctx, answer, false); err != nil {
				return client.Result{}, fmt.Errorf("hide the personal data: %w", err)
			}
		}
		return client.Result{}, fmt.Errorf("%s: %s", status, answer)
	}
	res := client.Result{JSON: answer, Awaiting: rec.status == http.StatusAccepted}
	if hide != nil {
		// An awaiting result names no secrets: the runtime takes none from it.
		if res.JSON, res.Secrets, err = hide(ctx, answer, !res.Awaiting); err != nil {
			return client.Result{}, fmt.Errorf("hide the personal data: %w", err)
		}
	}
	return res, nil
}

// request builds the operation's request from a call's input, which den
// has checked against the tool's input schema.
func (c opCall) request(input json.RawMessage) (method, target string, body []byte, err error) {
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(input, &fields); err != nil {
		return "", "", nil, err
	}
	path := c.op.Path
	query := url.Values{}
	for name, p := range c.params {
		v, given := fields[name]
		if !given {
			continue
		}
		delete(fields, name)
		values, verr := text(v)
		if verr != nil {
			return "", "", nil, fmt.Errorf("%s: %w", name, verr)
		}
		if p.In == "path" {
			if len(values) != 1 {
				return "", "", nil, fmt.Errorf("%s: a path parameter takes one value", name)
			}
			// PathEscape leaves dots alone, and a router resolves "..",
			// which would reach another operation.
			if values[0] == "." || values[0] == ".." {
				return "", "", nil, fmt.Errorf("%s: %q is not a value a path parameter can take", name, values[0])
			}
			path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(values[0]))
		} else {
			query[name] = values
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	switch {
	case c.merged:
		body, err = json.Marshal(fields)
	case len(bytes.TrimSpace(c.op.Body)) > 0:
		body = fields["body"]
	default:
		// No body.
	}
	return c.op.Method, path, body, err
}

// text converts a parameter's value to URL text. A string is used as is, a
// number or boolean as JSON writes it, and an array gives one value per
// item.
func text(v json.RawMessage) ([]string, error) {
	var list []json.RawMessage
	if json.Unmarshal(v, &list) == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, err := scalar(item)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	}
	s, err := scalar(v)
	return []string{s}, err
}

func scalar(v json.RawMessage) (string, error) {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s, nil
	}
	var x any
	if json.Unmarshal(v, &x) != nil {
		return "", errors.New("not JSON")
	}
	switch x.(type) {
	case float64, bool:
		return string(bytes.TrimSpace(v)), nil
	}
	return "", errors.New("a parameter takes a string, a number, a boolean or a list of them")
}

// prop is a property of an object schema, in the order it was written.
type prop struct {
	name   string
	schema json.RawMessage
}

// ordered reads a properties object with its keys in the order they were
// written, which is the order the model sees the fields in.
func ordered(data json.RawMessage) ([]prop, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("properties is not an object")
	}
	var out []prop
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := tok.(string)
		if !ok {
			return nil, errors.New("a property's name is not a string")
		}
		var schema json.RawMessage
		if err := dec.Decode(&schema); err != nil {
			return nil, err
		}
		out = append(out, prop{name, schema})
	}
	return out, nil
}

// described returns schema with description added, unless it already has
// one.
func described(schema json.RawMessage, description string) json.RawMessage {
	if len(bytes.TrimSpace(schema)) == 0 {
		schema = json.RawMessage(`{}`)
	}
	if description == "" {
		return schema
	}
	var m map[string]any
	if json.Unmarshal(schema, &m) != nil {
		return schema
	}
	if _, has := m["description"]; !has {
		m["description"] = description
	}
	out, _ := json.Marshal(m)
	return out
}

// objectSchema builds an object schema with props in the given order.
func objectSchema(props []prop, required []string, closed bool) json.RawMessage {
	var b bytes.Buffer
	b.WriteString(`{"type":"object","properties":{`)
	for i, p := range props {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(p.name)
		b.Write(name)
		b.WriteByte(':')
		var compact bytes.Buffer
		if json.Compact(&compact, p.schema) != nil {
			compact.Reset()
			compact.WriteString(`{}`)
		}
		b.Write(compact.Bytes())
	}
	b.WriteString(`}`)
	if len(required) > 0 {
		req, _ := json.Marshal(required)
		b.WriteString(`,"required":`)
		b.Write(req)
	}
	if closed {
		b.WriteString(`,"additionalProperties":false`)
	}
	b.WriteString(`}`)
	return b.Bytes()
}
