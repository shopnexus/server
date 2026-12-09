package e2e

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/den-agent/den/api"
)

// stubAgent stands in for the agent runtime, on den's contract: one POST
// /invocations, whose refusals are 200 with a code. A turn's last message
// with content is its script:
//
//	down   the runtime refuses the turn as unavailable
//	budget the model gateway refuses the first call: the agent's budget is
//	       spent
//	hold   the turn runs until a pause or a stop, keeping the steers it
//	       gets, so a test makes the turn's calls meanwhile (call)
//
// Any other script, and a turn the stub ran before (a resumed one), gets
// the answer "Đã xong.". A conversation the stub refuses gets its turns
// and controls refused as unavailable. Like den, the stub refuses a
// request whose session header names another conversation than its body.
type stubAgent struct {
	srv *httptest.Server

	mu      sync.Mutex
	turns   map[string]*stubTurn       // by turn id
	running map[string]*stubTurn       // by conversation id
	refused map[string]bool            // by conversation id
	waiting map[string]chan stubResult // calls waiting for their result, by conversation/call id
	files   map[string][]byte          // the bytes of the files calls name, by file id
	fetched map[string]int             // downloads, by conversation/call id
	nextID  int
}

// stubTurn is what the last run of a turn received.
type stubTurn struct {
	Instructions string
	History      []agentMessage
	Tools        map[string]bool // the shopnexus tools the turn got
	Sources      map[string]bool // the names of the turn's sources
	ReadOnly     map[string]bool // those marked read-only, which the turn's subagents get; "source tool" past shopnexus
	Background   map[string]bool // those marked background, named as ReadOnly
	Model        string
	ModelKey     string
	Vision       bool
	Attachments  []stubAttachment
	Decisions    []stubDecision
	Secrets      map[string]string
	Egress       *stubEgress
	Effort       string
	Compact      *string // the focus of a compaction the turn asked for
	Aside        string  // the question a turn asked aside
	Temperature  *float64
	Subagents    bool
	MemoryTool   bool
	Guard        bool // the turn asks the server to check what its model reads
	Skills       []api.Skill
	Plugins      []api.Plugin
	Steers       []stubControl

	id      string
	runs    int
	control chan stubControl
	calls   chan stubCall
}

// stubCall is a call a test makes as the turn's model, and stubResult
// what the server answered it with.
type stubCall struct {
	id     string // "" for a new call; a call's id runs it again
	agent  string // the subagent that makes it; "" for the turn's model
	source string
	tool   string
	input  json.RawMessage
	result chan stubResult
}

type stubResult struct {
	ConversationID string          `json:"conversation_id"`
	CallID         string          `json:"call_id"`
	Output         json.RawMessage `json:"output"`
	Error          string          `json:"error"`
	Pending        bool            `json:"pending"`
	Awaiting       bool            `json:"awaiting"`
	Declined       *struct {
		Reason string `json:"reason"`
	} `json:"declined"`
	// Secrets are the values the result names to hide from the turn.
	Secrets []stubSecret `json:"secrets"`
}

// stubSecret is a value a turn hides by name.
type stubSecret struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// stubDecision is a decision a turn or a steer carries: a call's outcome
// decided after it answered awaiting.
type stubDecision struct {
	Call struct {
		ID     string          `json:"id"`
		Source string          `json:"source"`
		Tool   string          `json:"tool"`
		Input  json.RawMessage `json:"input"`
	} `json:"call"`
	Output   json.RawMessage `json:"output"`
	Error    string          `json:"error"`
	Declined *struct {
		Reason string `json:"reason"`
	} `json:"declined"`
}

type stubControl struct {
	ConversationID string           `json:"conversation_id"`
	TurnID         string           `json:"turn_id"`
	What           string           `json:"action"`
	Content        string           `json:"content"`
	Context        string           `json:"context"`
	Attachments    []stubAttachment `json:"attachments"`
	Meta           json.RawMessage  `json:"meta"`
	Decisions      []stubDecision   `json:"decisions"`
}

// stubAttachment is a file a turn or a steer attaches, at a URL the
// runtime fetches it from.
type stubAttachment struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Digest string `json:"digest"`
}

// stubEgress is a turn's internet access.
type stubEgress struct {
	Hosts []string `json:"hosts"`
	Ask   bool     `json:"ask"`
}

// stubTurnRequest is the part of a turn the stub reads.
type stubTurnRequest struct {
	ConversationID string            `json:"conversation_id"`
	TurnID         string            `json:"turn_id"`
	Instructions   string            `json:"instructions"`
	History        []json.RawMessage `json:"history"`
	Sources        []struct {
		Name  string `json:"name"`
		Tools []struct {
			Name       string `json:"name"`
			ReadOnly   bool   `json:"readOnly"` //nolint:tagliatelle // the runtime's name
			Background bool   `json:"background"`
		} `json:"tools"`
	} `json:"sources"`
	Model       string           `json:"model"`
	ModelKey    string           `json:"model_key"`
	Vision      bool             `json:"vision"`
	Attachments []stubAttachment `json:"attachments"`
	Decisions   []stubDecision   `json:"decisions"`
	Secrets     []stubSecret     `json:"secrets"`
	Guard       json.RawMessage  `json:"guard"`
	Effort      string           `json:"effort"`
	Egress      *stubEgress      `json:"egress"`
	Compact     *struct {
		Focus string `json:"focus"`
	} `json:"compact"`
	Aside *struct {
		Question string `json:"question"`
	} `json:"aside"`
	Temperature *float64        `json:"temperature"`
	Subagents   json.RawMessage `json:"subagents"`
	MemoryTool  bool            `json:"memory_tool"`
	Skills      []api.Skill     `json:"skills"`
	Plugins     []api.Plugin    `json:"plugins"`
	Workspace   *struct {
		From *struct {
			Version string `json:"version"`
			URL     string `json:"url"`
		} `json:"from"`
		To *struct {
			Version string `json:"version"`
			URL     string `json:"url"`
		} `json:"to"`
	} `json:"workspace"`
	Deadline time.Time `json:"deadline"`
}

// refuseAs answers with a refusal of den's: status 200, and a code.
func refuseAs(w http.ResponseWriter, code, msg string) {
	answerJSON(w, map[string]string{"error": msg, "code": code})
}

func answerJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// agentMessage is a message of a conversation's history.
type agentMessage struct {
	Role    string          `json:"role"`
	Context string          `json:"context,omitempty"`
	Content string          `json:"content,omitempty"`
	Notice  bool            `json:"notice,omitempty"`
	Meta    json.RawMessage `json:"meta,omitempty"`
	Memory  []stubNote      `json:"memory,omitempty"`
	Skills  []string        `json:"skills,omitempty"`
	// Compaction marks a compaction's marker.
	Compaction *struct {
		Number  int    `json:"number"`
		Summary string `json:"summary"`
	} `json:"compaction,omitempty"`
}

// stubNote is a memory note a user message carries.
type stubNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func newAgent() *stubAgent {
	a := &stubAgent{
		turns: map[string]*stubTurn{}, running: map[string]*stubTurn{}, refused: map[string]bool{}, waiting: map[string]chan stubResult{},
		files:   map[string][]byte{},
		fetched: map[string]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /invocations", a.serveInvocation)
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
	}))
	return a
}

// serveInvocation takes a turn, a control or a call's result.
func (a *stubAgent) serveInvocation(w http.ResponseWriter, r *http.Request) {
	var inv struct {
		Turn       *stubTurnRequest `json:"turn"`
		Control    *stubControl     `json:"control"`
		CallResult *stubResult      `json:"call_result"`
		CallFile   *stubCallFile    `json:"call_file"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inv); err != nil {
		refuseAs(w, "bad_request", "bad invocation")
		return
	}
	var conversation string
	switch {
	case inv.Turn != nil:
		conversation = inv.Turn.ConversationID
	case inv.Control != nil:
		conversation = inv.Control.ConversationID
	case inv.CallResult != nil:
		conversation = inv.CallResult.ConversationID
	case inv.CallFile != nil:
		conversation = inv.CallFile.ConversationID
	default:
		refuseAs(w, "bad_request", "set one of turn, control, call_result and call_file")
		return
	}
	if r.Header.Get(api.SessionHeader) != conversation {
		refuseAs(w, "bad_request", "the session header names another conversation")
		return
	}
	switch {
	case inv.Turn != nil:
		a.serveTurn(w, r, *inv.Turn)
	case inv.Control != nil:
		a.serveControl(w, *inv.Control)
	case inv.CallFile != nil:
		a.serveFile(w, *inv.CallFile)
	default:
		a.serveResult(w, *inv.CallResult)
	}
}

func (a *stubAgent) url() string { return a.srv.URL }

// ran reads what the last run of a turn received.
func (a *stubAgent) ran(id string) stubTurn {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t, ok := a.turns[id]; ok {
		return *t
	}
	return stubTurn{}
}

// holding waits until turn id holds, so a call or a control finds it.
func (a *stubAgent) holding(id string) bool {
	for range 250 {
		a.mu.Lock()
		t, ok := a.turns[id]
		held := ok && t.control != nil
		a.mu.Unlock()
		if held {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// call makes a call of turn id's held run, as its model would, and
// returns what the server answered. ok is false when the turn does not
// hold.
func (a *stubAgent) call(id, tool string, input any) (res stubResult, ok bool) {
	return a.callOf(id, "shopnexus", tool, input)
}

// callOf is call to one of source's tools.
func (a *stubAgent) callOf(id, source, tool string, input any) (res stubResult, ok bool) {
	return a.callAs(id, "", source, tool, input)
}

// callAs is callOf as the call callID, so a call it names runs again, as
// den runs one again after a crash; "" makes a new call.
func (a *stubAgent) callAs(id, callID, source, tool string, input any) (res stubResult, ok bool) {
	b, _ := json.Marshal(input)
	return a.send(id, stubCall{id: callID, source: source, tool: tool, input: b})
}

// callBy is callOf as subagent agent makes it.
func (a *stubAgent) callBy(id, agent, source, tool string, input any) (res stubResult, ok bool) {
	b, _ := json.Marshal(input)
	return a.send(id, stubCall{agent: agent, source: source, tool: tool, input: b})
}

// send makes call c of turn id's held run and waits for its answer.
func (a *stubAgent) send(id string, c stubCall) (res stubResult, ok bool) {
	a.mu.Lock()
	t, found := a.turns[id]
	var calls chan stubCall
	if found {
		calls = t.calls
	}
	a.mu.Unlock()
	if calls == nil {
		return stubResult{}, false
	}
	c.result = make(chan stubResult, 1)
	select {
	case calls <- c:
	case <-time.After(5 * time.Second):
		return stubResult{}, false
	}
	select {
	case res = <-c.result:
		return res, true
	case <-time.After(10 * time.Second):
		return stubResult{}, false
	}
}

// stubCallFile asks for the bytes of a file a call names.
type stubCallFile struct {
	ConversationID string `json:"conversation_id"`
	CallID         string `json:"call_id"`
	File           string `json:"file"`
}

// stubFile is a file of the workspace a call names. A body of nil is a
// directory; digest "" is body's own.
type stubFile struct {
	path   string
	body   []byte
	size   int64
	digest string
}

// callWithFile makes call callID ("" for a new one) of turn id's held run
// whose input names f in field, as den gives a workspace-path field;
// extra are the input's other fields.
func (a *stubAgent) callWithFile(id, callID, source, tool, field string, f stubFile, extra map[string]any) (stubResult, bool) {
	a.mu.Lock()
	a.nextID++
	file := fmt.Sprint("file-", a.nextID)
	a.files[file] = f.body
	a.mu.Unlock()
	kind := api.FileRegular
	if f.body == nil {
		kind = api.FileDirectory
	}
	if f.digest == "" {
		f.digest = digestOf(f.body)
	}
	input := map[string]any{field: api.File{ID: file, Path: f.path, Type: kind, Size: f.size, Digest: f.digest}}
	maps.Copy(input, extra)
	return a.callAs(id, callID, source, tool, input)
}

// serveFile answers a file a call names with its bytes, as den does.
func (a *stubAgent) serveFile(w http.ResponseWriter, f stubCallFile) {
	a.mu.Lock()
	_, waiting := a.waiting[f.ConversationID+"/"+f.CallID]
	body, ok := a.files[f.File]
	a.fetched[f.ConversationID+"/"+f.CallID]++
	a.mu.Unlock()
	if !waiting || !ok {
		refuseAs(w, "no_call", "no such call or file")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(body)
}

// refuse makes the runtime fail conversation's turns and controls, or
// take them again.
func (a *stubAgent) refuse(conversation string, refused bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refused[conversation] = refused
}

func (a *stubAgent) serveTurn(w http.ResponseWriter, r *http.Request, req stubTurnRequest) {
	if req.TurnID == "" || req.Deadline.IsZero() {
		refuseAs(w, "bad_request", "bad turn")
		return
	}
	history := make([]agentMessage, 0, len(req.History))
	for _, raw := range req.History {
		var m agentMessage
		if json.Unmarshal(raw, &m) != nil {
			refuseAs(w, "bad_request", "bad message")
			return
		}
		history = append(history, m)
	}
	script := ""
	for i := range slices.Backward(history) {
		if m := &history[i]; m.Role == "user" && m.Content != "" {
			script = strings.TrimSpace(m.Content)
			break
		}
	}
	a.mu.Lock()
	if script == "down" || a.refused[req.ConversationID] {
		a.mu.Unlock()
		refuseAs(w, "unavailable", "down")
		return
	}
	if _, busy := a.running[req.ConversationID]; busy {
		a.mu.Unlock()
		refuseAs(w, "busy", "busy")
		return
	}
	t := a.turns[req.TurnID]
	if t == nil {
		t = &stubTurn{id: req.TurnID}
		a.turns[req.TurnID] = t
	}
	t.runs++
	if t.runs > 1 {
		script = ""
	}
	tools, readOnly, background, sources := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, src := range req.Sources {
		sources[src.Name] = true
		for _, tool := range src.Tools {
			name := src.Name + " " + tool.Name
			if src.Name == "shopnexus" {
				tools[tool.Name] = true
				name = tool.Name
			}
			readOnly[name], background[name] = tool.ReadOnly, tool.Background
		}
	}
	t.ReadOnly, t.Background, t.Sources = readOnly, background, sources
	t.Instructions, t.History, t.Tools, t.Model, t.ModelKey = req.Instructions, history, tools, req.Model, req.ModelKey
	t.Vision, t.Attachments, t.Decisions = req.Vision, req.Attachments, req.Decisions
	t.Effort, t.Temperature, t.Subagents = req.Effort, req.Temperature, len(req.Subagents) > 0 && string(req.Subagents) != "null"
	t.MemoryTool, t.Guard = req.MemoryTool, len(req.Guard) > 0 && string(req.Guard) != "null"
	t.Skills, t.Plugins = req.Skills, req.Plugins
	t.Compact, t.Aside, t.Egress = nil, "", req.Egress
	if req.Compact != nil {
		t.Compact = &req.Compact.Focus
	}
	if req.Aside != nil {
		t.Aside = req.Aside.Question
	}
	t.Secrets = map[string]string{}
	for _, s := range req.Secrets {
		t.Secrets[s.Name] = s.Value
	}
	a.running[req.ConversationID] = t
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.running, req.ConversationID)
		t.control, t.calls = nil, nil
		a.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	send := func(event string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		_ = http.NewResponseController(w).Flush()
	}
	result := func(stop string, messages ...agentMessage) {
		send("result", map[string]any{
			"messages": messages, "stop": stop,
			"usage": map[string]int{"input_tokens": 100, "output_tokens": 10, "cached_tokens": 40},
		})
	}
	if req.Aside != nil {
		// As den: one model call, no message, the answer in the result.
		send("result", map[string]any{"stop": "done", "aside": "Bên lề: " + req.Aside.Question, "usage": map[string]int{}})
		return
	}
	if req.Compact != nil {
		send("compacting", map[string]string{"type": "compacting"})
		send("compacted", map[string]string{"type": "compacted"})
		marker := agentMessage{Role: "user", Notice: true, Content: "[the conversation was compacted]"}
		marker.Compaction = &struct {
			Number  int    `json:"number"`
			Summary string `json:"summary"`
		}{1, "Tóm tắt: " + req.Compact.Focus}
		send("step", map[string]any{"type": "step", "messages": []agentMessage{marker}})
		result("done", marker)
		return
	}
	if script == "budget" {
		send("step_failed", map[string]string{"type": "step_failed", "err": "openai: 402 Payment Required"})
		result("budget")
		return
	}
	if script == "hold" {
		send("tool_call", map[string]string{"type": "tool_call", "tool_call_id": "c1", "tool": "shell", "input": "shopnexus getAccount"})
		send("tool_result", map[string]string{"type": "tool_result", "tool_call_id": "c1", "tool": "shell", "output": "{}"})
		control := make(chan stubControl, 4)
		calls := make(chan stubCall)
		a.mu.Lock()
		t.control, t.calls = control, calls
		a.mu.Unlock()
		for {
			select {
			case c := <-calls:
				a.mu.Lock()
				id := c.id
				if id == "" {
					a.nextID++
					id = fmt.Sprint("call-", a.nextID)
				}
				a.waiting[req.ConversationID+"/"+id] = c.result
				a.mu.Unlock()
				send("call", map[string]any{"id": id, "source": c.source, "tool": c.tool, "input": c.input, "agent": c.agent})
				continue
			case c := <-control:
				if c.What == "steer" {
					a.mu.Lock()
					t.Steers = append(t.Steers, c)
					a.mu.Unlock()
					// As den, the steer joins the history in a step, with
					// its meta, and a notice of its files after it.
					step := []agentMessage{{Role: "user", Context: c.Context, Content: c.Content, Meta: c.Meta}}
					if len(c.Attachments) > 0 {
						step = append(step, agentMessage{Role: "user", Content: "[the user attached files]", Notice: true})
					}
					send("step", map[string]any{"type": "step", "messages": step})
					continue
				}
				if c.What == "pause" {
					result("paused")
				} else {
					result("stopped")
				}
			case <-time.After(time.Until(req.Deadline)):
				result("deadline")
			case <-r.Context().Done():
			}
			return
		}
	}
	send("text", map[string]string{"type": "text", "delta": "Đã "})
	send("text", map[string]string{"type": "text", "delta": "xong."})
	answer := agentMessage{Role: "assistant", Content: "Đã xong."}
	send("step", map[string]any{"type": "step", "messages": []agentMessage{answer}})
	result("done", answer)
}

// serveControl is the runtime's pause, stop and steer of the turn running
// in a conversation.
func (a *stubAgent) serveControl(w http.ResponseWriter, c stubControl) {
	conversation := c.ConversationID
	a.mu.Lock()
	t, ok := a.running[conversation]
	refused := a.refused[conversation]
	var control chan stubControl
	if ok {
		control = t.control
	}
	a.mu.Unlock()
	switch {
	case refused:
		refuseAs(w, "unavailable", "down")
	case c.What != "pause" && c.What != "stop" && c.What != "steer" && c.What != "aside":
		refuseAs(w, "bad_request", "no such action")
	case !ok || control == nil || t.id != c.TurnID:
		refuseAs(w, "no_turn", "no turn runs")
	case c.What == "aside":
		// As den: answered at once, the turn goes on as it was.
		answerJSON(w, map[string]any{"answer": "Đang làm: " + c.Content, "usage": map[string]int{}})
	default:
		control <- c
		answerJSON(w, struct{}{})
	}
}

// serveResult takes a call's result from the server.
func (a *stubAgent) serveResult(w http.ResponseWriter, res stubResult) {
	key := res.ConversationID + "/" + res.CallID
	a.mu.Lock()
	wait, ok := a.waiting[key]
	delete(a.waiting, key)
	a.mu.Unlock()
	if !ok {
		refuseAs(w, "no_call", "no such call")
		return
	}
	wait <- res
	answerJSON(w, struct{}{})
}

// downloads is how often the server downloaded a file call callID of
// conversation names.
func (a *stubAgent) downloads(conversation, callID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fetched[conversation+"/"+callID]
}
