package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/den-agent/den/api"

	"github.com/shopnexus/server/internal/agent/repository"
)

// memGuard names hidden values as agent_hidden_values does.
type memGuard struct {
	repository.Guard

	mu    sync.Mutex
	rows  []repository.Hidden
	calls int
}

func (m *memGuard) NameHidden(_ context.Context, conv uuid.UUID, list []repository.ToHide, at time.Time) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	out := make([]string, len(list))
	for i, v := range list {
		for j := range m.rows {
			if bytes.Equal(m.rows[j].Digest, v.Digest) {
				out[i], m.rows[j].SeenAt = m.rows[j].Name, at
			}
		}
		if out[i] != "" {
			continue
		}
		n := 0
		for j := range m.rows {
			if m.rows[j].Kind == v.Kind {
				n++
			}
		}
		out[i] = v.Kind.Prefix() + "_" + strconv.Itoa(n+1)
		m.rows = append(m.rows, repository.Hidden{
			ConversationID: conv, Name: out[i], Kind: v.Kind, Digest: v.Digest, Value: v.Value, CreatedAt: at, SeenAt: at,
		})
	}
	return out, nil
}

// plainBox seals nothing, so a test reads the values.
type plainBox struct{}

func (plainBox) Seal(plain, _ []byte) []byte           { return plain }
func (plainBox) Open(sealed, _ []byte) ([]byte, error) { return sealed, nil }

func newGuardOf(t *testing.T, sent int) (*turnGuard, *memGuard) {
	t.Helper()
	repo := &memGuard{}
	s := New(Deps{Guard: repo, Box: plainBox{}, GuardKey: []byte("k"), Now: time.Now})
	list := make([]api.Secret, sent)
	for i := range list {
		list[i] = api.Secret{Name: "KEY_" + strconv.Itoa(i), Value: "value-0123456789"}
	}
	return s.newTurnGuard(uuid.NewV7(), list), repo
}

func secretNames(list []api.Secret) string {
	names := make([]string, 0, len(list))
	for _, x := range list {
		names = append(names, x.Name+"="+x.Value)
	}
	return strings.Join(names, " ")
}

// A command's output: a value written as kept is the runtime's to mask, one
// written another way becomes its mark; a name stays the value's.
func TestGuardCheck(t *testing.T) {
	t.Parallel()
	g, _ := newGuardOf(t, 0)
	ans, err := g.check(t.Context(), "khách: lan@example.com, 0912 345 678\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := secretNames(ans.Secrets); got != "EMAIL_1=lan@example.com PHONE_1=+84912345678" {
		t.Fatalf("secrets %s", got)
	}
	if ans.Text == nil || *ans.Text != "khách: lan@example.com, [hidden: PHONE_1]\n" {
		t.Fatalf("text %v", ans.Text)
	}
	// The same phone again, as kept: the turn has it, the runtime masks it.
	ans, err = g.check(t.Context(), "gọi +84912345678 lúc 9h")
	if err != nil || ans.Text != nil || len(ans.Secrets) != 0 {
		t.Fatalf("again %+v %v", ans, err)
	}
	if ans, _ = g.check(t.Context(), "order a3c1e0b2-4f5d-4e6a-9b7c-8d9e0f1a2b3c 1.250.000 ₫"); ans.Text != nil || ans.Secrets != nil {
		t.Fatalf("nothing personal %+v", ans)
	}
}

// Past the turn's 20 secrets a value is only a mark.
func TestGuardPastTheLimit(t *testing.T) {
	t.Parallel()
	g, repo := newGuardOf(t, 19)
	ans, err := g.check(t.Context(), "a@example.com b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := secretNames(ans.Secrets); got != "EMAIL_1=a@example.com" {
		t.Fatalf("secrets %s", got)
	}
	if ans.Text == nil || *ans.Text != "a@example.com [hidden: EMAIL_2]" {
		t.Fatalf("text %v", ans.Text)
	}
	if len(repo.rows) != 2 {
		t.Fatalf("stored %d", len(repo.rows))
	}
}

// A tool's JSON: every value is its mark and the JSON stays valid; an
// awaiting result gives no secrets.
func TestGuardHide(t *testing.T) {
	t.Parallel()
	g, _ := newGuardOf(t, 0)
	out, secrets, err := g.hide(t.Context(), []byte(`{"id":"0198f1a2-7b3c-7def-8123-456789abcdef","phone":"+84912345678",`+
		`"street":"12 Nguyễn Trãi","commune":"Phường Bến Thành","note":"stk 0071001234567","total":1250000}`), true)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"0198f1a2-7b3c-7def-8123-456789abcdef","phone":"[hidden: PHONE_1]","street":"[hidden: ADDRESS_1]",` +
		`"commune":"Phường Bến Thành","note":"stk [hidden: BANK_ACCOUNT_1]","total":1250000}`
	if string(out) != want || !json.Valid(out) {
		t.Fatalf("hidden %s", out)
	}
	if got := secretNames(secrets); got != "PHONE_1=+84912345678 ADDRESS_1=12 Nguyễn Trãi BANK_ACCOUNT_1=0071001234567" {
		t.Fatalf("secrets %s", got)
	}
	// A number out of a string becomes a string.
	out, secrets, err = g.hide(t.Context(), []byte(`{"note":"stk", "stk_list": "x"}`+"\n"+`{"a": "stk", "n": 19036789012345}`), false)
	if err != nil || secrets != nil || !strings.Contains(string(out), `"n": "[hidden: BANK_ACCOUNT_2]"`) {
		t.Fatalf("number %s %v %v", out, secrets, err)
	}
	if _, ok := g.given["BANK_ACCOUNT_2"]; ok {
		t.Fatal("an awaiting result gave a secret")
	}
}

func TestJSONStrings(t *testing.T) {
	t.Parallel()
	text := `{"a\"b": 12, "c": "x\\"}`
	in := jsonStrings(text)
	for i, want := range map[int]bool{0: false, 2: true, 4: true, 9: false, 19: true, 21: true, 23: false} {
		if in(i) != want {
			t.Errorf("%d (%q): %v", i, text[i], !want)
		}
	}
}
