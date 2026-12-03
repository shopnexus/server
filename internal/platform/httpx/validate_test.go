package httpx

import (
	"bytes"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

const thingsSpec = `
openapi: 3.2.0
info: {title: t, version: "1"}
paths:
  /things:
    post:
      operationId: createThing
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              required: [name]
              properties:
                name: {type: string, minLength: 2}
      responses:
        "201": {description: created}
`

// thingsServer validates against thingsSpec and echoes the decoded name.
func thingsServer(t *testing.T) http.Handler {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(thingsSpec))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	r := NewRouter()
	r.HandleFunc("POST /things", func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		if bindErr := Bind(req, &in); bindErr != nil {
			WriteError(w, req, log, bindErr)
			return
		}
		Respond(w, http.StatusCreated, in)
	})
	validate, err := ValidateRequests(doc, r.Routes(), log)
	if err != nil {
		t.Fatal(err)
	}
	return Trace(discard())(validate(r))
}

func post(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/things", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return record(h, req)
}

func TestValidBodyReachesHandler(t *testing.T) {
	t.Parallel()
	rec := post(t, thingsServer(t), `{"name":"ab"}`)
	if rec.Code != 201 || rec.Body.String() != `{"name":"ab"}`+"\n" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestShortNameIsInvalidRequest(t *testing.T) {
	t.Parallel()
	rec := post(t, thingsServer(t), `{"name":"a"}`)
	b := decodeError(t, rec)
	if rec.Code != 400 || b.Error.Code != "invalid_request" || b.Error.Fields["name"] != "minLength" || b.Error.FieldCodes["name"] != "too_short" {
		t.Fatalf("%d %+v", rec.Code, b)
	}
}

func TestUnknownFieldIsInvalidRequest(t *testing.T) {
	t.Parallel()
	rec := post(t, thingsServer(t), `{"name":"ab","extra":1}`)
	b := decodeError(t, rec)
	if rec.Code != 400 || b.Error.Code != "invalid_request" || b.Error.Fields["extra"] != "additionalProperties" || b.Error.FieldCodes["extra"] != "unknown" {
		t.Fatalf("%d %+v", rec.Code, b)
	}
}

// nestedSpec has no $ref, so kin-openapi checks it with its JSON Schema
// 2020-12 engine. That engine's error for a body with problems at two
// depths has an error for inner or list with several causes and no keyword.
const nestedSpec = `
openapi: 3.2.0
info: {title: t, version: "1"}
paths:
  /things:
    post:
      operationId: createThing
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              dependentRequired: {phone: [region]}
              properties:
                name: {type: string, minLength: 2}
                phone: {type: string}
                region: {type: string}
                inner:
                  type: object
                  additionalProperties: false
                  properties:
                    n: {type: string, minLength: 2}
                list:
                  type: array
                  items: {type: string, minLength: 2}
      responses:
        "201": {description: created}
`

func TestEveryProblemNamesItsKeyword(t *testing.T) {
	t.Parallel()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(nestedSpec))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRouter()
	r.HandleFunc("POST /things", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	validate, err := ValidateRequests(doc, r.Routes(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	h := Trace(discard())(validate(r))
	for body, want := range map[string]map[string]string{
		`{"extra":1,"inner":{"n":"1","z":1}}`: {"extra": "additionalProperties", "inner.n": "minLength", "inner.z": "additionalProperties"},
		`{"extra":1,"list":["1","2"]}`:        {"extra": "additionalProperties", "list.0": "minLength", "list.1": "minLength"},
		`{"name":"1","phone":"0912"}`:         {"name": "minLength", "region": "required"},
	} {
		rec := post(t, h, body)
		if b := decodeError(t, rec); rec.Code != 400 || !maps.Equal(b.Error.Fields, want) {
			t.Errorf("%s: %d %v, want %v", body, rec.Code, b.Error.Fields, want)
		}
	}
}

func TestMalformedJSON(t *testing.T) {
	t.Parallel()
	rec := post(t, thingsServer(t), `{`)
	if b := decodeError(t, rec); rec.Code != 400 || b.Error.Code != "malformed_json" {
		t.Fatalf("%d %+v", rec.Code, b)
	}
}

func TestEmptyBodyIsInvalidRequest(t *testing.T) {
	t.Parallel()
	rec := post(t, thingsServer(t), ``)
	if b := decodeError(t, rec); rec.Code != 400 || b.Error.Code != "invalid_request" || b.Error.Fields["body"] != "required" || b.Error.FieldCodes["body"] != "required" {
		t.Fatalf("%d %+v", rec.Code, b)
	}
}

func TestBodyOverOneMegabyte(t *testing.T) {
	t.Parallel()
	big := `{"name":"` + strings.Repeat("a", 1<<20) + `"}`
	rec := post(t, thingsServer(t), big)
	if b := decodeError(t, rec); rec.Code != 413 || b.Error.Code != "body_too_large" {
		t.Fatalf("%d %+v", rec.Code, b)
	}
}

// An operation of the spec that the mux does not serve is not validated:
// any body gets the mux's 404 for an unknown path.
func TestUnservedOperationPassesThrough(t *testing.T) {
	t.Parallel()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(thingsSpec))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRouter()
	validate, err := ValidateRequests(doc, r.Routes(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	h := Trace(discard())(validate(r))
	unknown := record(h, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/elsewhere", http.NoBody))
	for _, body := range []string{`{"name":"ab"}`, `{"name":"a"}`, `{`, ``} {
		rec := post(t, h, body)
		if rec.Code != unknown.Code || rec.Body.String() != unknown.Body.String() {
			t.Errorf("%q: %d %s, want %d %s", body, rec.Code, rec.Body, unknown.Code, unknown.Body)
		}
	}
}

func TestPathOutsideSpecPassesThrough(t *testing.T) {
	t.Parallel()
	rec := record(thingsServer(t), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/elsewhere", http.NoBody))
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != 404 {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

func TestValidationNeverLogsTheBody(t *testing.T) {
	t.Parallel()
	doc, _ := openapi3.NewLoader().LoadFromData([]byte(thingsSpec))
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	validate, _ := ValidateRequests(doc, []Route{{Method: "POST", Path: "/things"}}, log)
	h := Trace(discard())(validate(NewRouter()))

	rec := post(t, h, `{"name":"ab","extra":"hunter2-otp-583920"}`)
	if rec.Code != 400 {
		t.Fatalf("%d", rec.Code)
	}
	if strings.Contains(logs.String(), "hunter2") || strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("request value leaked\nlog: %s\nbody: %s", logs.String(), rec.Body.String())
	}
}

const formatsSpec = `
openapi: 3.2.0
info: {title: t, version: "1"}
paths:
  /items/{id}:
    get:
      operationId: getItem
      parameters:
        - {name: id, in: path, required: true, schema: {type: string, format: uuid}}
      responses:
        "200": {description: ok}
  /contacts:
    post:
      operationId: addContact
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              properties:
                email: {type: string, format: email}
      responses:
        "201": {description: created}
`

func TestFormatsAreValidated(t *testing.T) {
	t.Parallel()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(formatsSpec))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRouter()
	r.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.HandleFunc("POST /contacts", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	validate, _ := ValidateRequests(doc, r.Routes(), slog.New(slog.DiscardHandler))
	h := Trace(discard())(validate(r))

	if rec := record(h, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/items/not-a-uuid", http.NoBody)); rec.Code != 400 {
		t.Errorf("bad uuid: %d", rec.Code)
	}
	if rec := record(h, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/items/01928c3e-7b5a-7c1e-8a2b-3c4d5e6f7a8b", http.NoBody)); rec.Code != 200 {
		t.Errorf("good uuid: %d", rec.Code)
	}
	for body, want := range map[string]int{`{"email":"not-an-email"}`: 400, `{"email":"linh@example.com"}`: 201} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/contacts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if rec := record(h, req); rec.Code != want {
			t.Errorf("%s: %d, want %d", body, rec.Code, want)
		}
	}
}

const filesSpec = `
openapi: 3.2.0
info: {title: t, version: "1"}
paths:
  /files:
    post:
      operationId: uploadFile
      parameters:
        - {name: name, in: query, required: true, schema: {type: string, minLength: 1}}
      requestBody:
        required: true
        content:
          application/octet-stream:
            schema: {type: string, format: binary}
      responses:
        "201": {description: created}
`

// A binary body is left for its handler, whatever its size; the
// parameters are still checked.
func TestBinaryBodyReachesHandler(t *testing.T) {
	t.Parallel()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(filesSpec))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	r := NewRouter()
	r.HandleFunc("POST /files", func(w http.ResponseWriter, req *http.Request) {
		n, _ := io.Copy(io.Discard, req.Body)
		Respond(w, http.StatusCreated, map[string]int64{"read": n})
	})
	validate, err := ValidateRequests(doc, r.Routes(), log)
	if err != nil {
		t.Fatal(err)
	}
	h := Trace(discard())(validate(r))
	send := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(make([]byte, 3<<20)))
		req.Header.Set("Content-Type", "application/octet-stream")
		return record(h, req)
	}
	if rec := send("/files?name=a.bin"); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"read":3145728`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := send("/files"); rec.Code != http.StatusBadRequest {
		t.Fatalf("without name: %d %s", rec.Code, rec.Body)
	}
}
