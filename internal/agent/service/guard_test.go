package service

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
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

func (m *memGuard) Hidden(_ context.Context, conv uuid.UUID) ([]repository.Hidden, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []repository.Hidden
	for i := range slices.Backward(m.rows) {
		if m.rows[i].ConversationID == conv {
			out = append(out, m.rows[i])
		}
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

// A command's output: every value becomes its mark, whether or not the
// runtime took it as a secret; a name stays the value's.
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
	if ans.Text == nil || *ans.Text != "khách: [hidden: EMAIL_1], [hidden: PHONE_1]\n" {
		t.Fatalf("text %v", ans.Text)
	}
	// The same phone again, as kept: masked here too, in case the runtime
	// never took the secret, which is given again.
	ans, err = g.check(t.Context(), "gọi +84912345678 lúc 9h, 0912345678")
	if err != nil || ans.Text == nil || *ans.Text != "gọi [hidden: PHONE_1] lúc 9h, [hidden: PHONE_1]" ||
		secretNames(ans.Secrets) != "PHONE_1=+84912345678" {
		t.Fatalf("again %+v %v", ans, err)
	}
	if ans, _ = g.check(t.Context(), "order a3c1e0b2-4f5d-4e6a-9b7c-8d9e0f1a2b3c 1.250.000 ₫"); ans.Text != nil || ans.Secrets != nil {
		t.Fatalf("nothing personal %+v", ans)
	}
}

// Past the turn's 20 secrets, or under 8 bytes, a value is only a mark.
func TestGuardPastTheLimit(t *testing.T) {
	t.Parallel()
	g, repo := newGuardOf(t, 19)
	ans, err := g.check(t.Context(), "a@example.com b@example.com a@b.vn")
	if err != nil {
		t.Fatal(err)
	}
	if got := secretNames(ans.Secrets); got != "EMAIL_1=a@example.com" {
		t.Fatalf("secrets %s", got)
	}
	if ans.Text == nil || *ans.Text != "[hidden: EMAIL_1] [hidden: EMAIL_2] [hidden: EMAIL_3]" {
		t.Fatalf("text %v", ans.Text)
	}
	if len(repo.rows) != 3 {
		t.Fatalf("stored %d", len(repo.rows))
	}
	g, _ = newGuardOf(t, 0)
	if ans, err = g.check(t.Context(), "gửi a@b.vn"); err != nil || ans.Text == nil || *ans.Text != "gửi [hidden: EMAIL_1]" || ans.Secrets != nil {
		t.Fatalf("a short value %+v %v", ans, err)
	}
}

// A name the turn holds is given again with the value it holds, never
// another, which the runtime would refuse.
func TestGuardGivenByName(t *testing.T) {
	t.Parallel()
	g, _ := newGuardOf(t, 0)
	g.given["EMAIL_1"] = "value-0123456789"
	ans, err := g.check(t.Context(), "lan@example.com")
	if err != nil || secretNames(ans.Secrets) != "EMAIL_1=value-0123456789" {
		t.Fatalf("resent %+v %v", ans, err)
	}
}

// A tool's JSON: every value in a string is its mark, numbers and other
// fields stay; an awaiting result gives no secrets.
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
	// A number keeps its type, and words of one field do not reach another.
	for _, text := range []string{`{"bank":"vcb","balance":25000000}`, `{"a": "stk", "n": 19036789012345}`} {
		if out, secrets, err = g.hide(t.Context(), []byte(text), true); err != nil || string(out) != text || secrets != nil {
			t.Fatalf("%s: %s %v %v", text, out, secrets, err)
		}
	}
	out, secrets, err = g.hide(t.Context(), []byte(`{"note":"stk 19036789012345"}`), false)
	if err != nil || secrets != nil || string(out) != `{"note":"stk [hidden: BANK_ACCOUNT_2]"}` {
		t.Fatalf("awaiting %s %v %v", out, secrets, err)
	}
	if _, ok := g.given["BANK_ACCOUNT_2"]; ok {
		t.Fatal("an awaiting result gave a secret")
	}
}

// Two spellings of one street are one value.
func TestGuardAddressDigest(t *testing.T) {
	t.Parallel()
	g, _ := newGuardOf(t, 0)
	a, _, err := g.hide(t.Context(), []byte(`{"street":"Số 12 Nguyễn Trãi"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := g.hide(t.Context(), []byte(`{"street":"12 nguyễn  trãi"}`), false)
	if err != nil || string(a) != `{"street":"[hidden: ADDRESS_1]"}` || !bytes.Equal(b, a) {
		t.Fatalf("%s %s %v", a, b, err)
	}
}

// At a turn's start the hidden values take half the room members left,
// the last seen first, and none under 8 bytes.
func TestHiddenOfRoom(t *testing.T) {
	t.Parallel()
	repo := &memGuard{}
	s := New(Deps{Guard: repo, Box: plainBox{}, GuardKey: []byte("k"), Now: time.Now})
	conv := uuid.NewV7()
	g := s.newTurnGuard(conv, nil)
	if _, _, err := g.hide(t.Context(), []byte(`{"note":"a@b.vn x1@example.com x2@example.com x3@example.com"}`), false); err != nil {
		t.Fatal(err)
	}
	got, err := s.hiddenOf(t.Context(), conv, 2)
	if err != nil || len(got) != 2 || slices.ContainsFunc(got, func(x api.Secret) bool { return x.Name == "EMAIL_1" }) {
		t.Fatalf("hidden %+v %v", got, err)
	}
}

// A web search query that holds a personal value, or a secret's value as
// $NAME expands to, is caught; a plain one is not.
func TestGuardHolds(t *testing.T) {
	t.Parallel()
	g, _ := newGuardOf(t, 1)
	for q, want := range map[string]bool{
		"lịch nghỉ Tết GHTK 2027":       false,
		"khách lan@example.com":         true,
		"số 0912 345 678 lừa đảo":       true,
		"token value-0123456789 leaked": true,
	} {
		if got := g.holds(q); got != want {
			t.Errorf("%q: got %v", q, got)
		}
	}
}
