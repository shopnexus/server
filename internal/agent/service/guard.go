package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/den-agent/den/api"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
)

// Guardrails is the AIGuardrails schema: what the guard does to what the
// console agent reads.
type Guardrails struct {
	HidePersonalData bool `json:"hide_personal_data"`
}

// defaultGuardrails are the guardrails before an admin sets them.
var defaultGuardrails = Guardrails{HidePersonalData: true}

// HiddenValue is the AgentHiddenValue schema: a personal value the guard
// hid from a conversation's agent, revealed to a member.
type HiddenValue struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// HideResult hides the personal data in a tool's JSON result: it returns
// the result with each value as its mark, and, when give, the values the
// turn's secrets lack, which the result names (client.Result.Secrets).
type HideResult func(ctx context.Context, output []byte, give bool) ([]byte, []api.Secret, error)

// Guardrails reads the guardrails, the defaults when no admin set them.
func (s *Agent) Guardrails(ctx context.Context) (Guardrails, error) {
	g, ok, err := s.d.Guard.Guardrails(ctx)
	if err != nil {
		return Guardrails{}, fmt.Errorf("read the guardrails: %w", err)
	}
	if !ok {
		return defaultGuardrails, nil
	}
	return Guardrails{HidePersonalData: g.HidePersonalData}, nil
}

// SetGuardrails replaces the guardrails from the next turn on.
func (s *Agent) SetGuardrails(ctx context.Context, caller authn.ConsoleMember, in Guardrails) (Guardrails, error) {
	now := s.d.Now().UTC()
	err := s.d.Guard.SetGuardrails(ctx, repository.Guardrails{
		HidePersonalData: in.HidePersonalData, UpdatedBy: caller.MemberID, UpdatedAt: now,
	}, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIGuardrails, Target: audit.AISettings("guardrails"),
		Details: map[string]any{"hide_personal_data": in.HidePersonalData}, At: now,
	})
	if err != nil {
		return Guardrails{}, fmt.Errorf("set the guardrails: %w", err)
	}
	return in, nil
}

// RevealHidden reads a value the guard hid from a conversation's agent,
// for a member who may open the conversation.
func (s *Agent) RevealHidden(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name string) (HiddenValue, error) {
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return HiddenValue{}, err
	}
	if !domain.GuardName(name) {
		return HiddenValue{}, domain.ErrHiddenNotFound
	}
	h, err := s.d.Guard.HiddenValue(ctx, conversation, name)
	if errors.Is(err, repository.ErrNotFound) {
		return HiddenValue{}, domain.ErrHiddenNotFound
	}
	if err != nil {
		return HiddenValue{}, fmt.Errorf("read the hidden value: %w", err)
	}
	plain, err := s.d.Box.Open(h.Value, hiddenAAD(conversation, h.Digest))
	if err != nil {
		return HiddenValue{}, fmt.Errorf("open the hidden value: %w", err)
	}
	return HiddenValue{Name: h.Name, Kind: string(h.Kind), Value: string(plain)}, nil
}

// hiddenAAD binds a sealed hidden value to its conversation and digest.
func hiddenAAD(conversation uuid.UUID, digest []byte) []byte {
	return []byte(conversation.String() + "/hidden/" + hex.EncodeToString(digest))
}

// digestOf is a value's keyed hash, which finds it again in the
// conversation without its plain text.
func (s *Agent) digestOf(kind domain.PersonalKind, value string) []byte {
	m := hmac.New(sha256.New, s.d.GuardKey)
	m.Write([]byte(string(kind) + "\x00" + value))
	return m.Sum(nil)
}

// turnGuard hides the personal data a turn's agent reads, under names that
// stay the conversation's. It counts the turn's secrets as the runtime
// does: past domain.MaxSecrets a value is only a mark.
type turnGuard struct {
	s            *Agent
	conversation uuid.UUID
	mu           sync.Mutex
	given        map[string]bool // the names the turn's secrets hold
	count        int             // the turn's secrets in all
}

func (s *Agent) newTurnGuard(conversation uuid.UUID, sent []api.Secret) *turnGuard {
	g := &turnGuard{s: s, conversation: conversation, given: map[string]bool{}, count: len(sent)}
	for _, x := range sent {
		g.given[x.Name] = true
	}
	return g
}

// named is a value found in a text, with its name and whether the turn
// holds it as a secret.
type named struct {
	domain.Personal

	name   string
	secret bool
}

// name names the values found in a text, and gives the turn as secrets
// those it lacks while there is room; it returns those it gave.
func (g *turnGuard) name(ctx context.Context, found []domain.Personal, give bool) ([]named, []api.Secret, error) {
	list := make([]repository.ToHide, len(found))
	for i, p := range found {
		digest := g.s.digestOf(p.Kind, p.Value)
		list[i] = repository.ToHide{
			Kind: p.Kind, Digest: digest, Value: g.s.d.Box.Seal([]byte(p.Value), hiddenAAD(g.conversation, digest)),
		}
	}
	names, err := g.s.d.Guard.NameHidden(ctx, g.conversation, list, g.s.d.Now().UTC().Truncate(time.Microsecond))
	if err != nil {
		return nil, nil, fmt.Errorf("name the hidden values: %w", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]named, len(found))
	var secrets []api.Secret
	for i, p := range found {
		n := names[i]
		if give && !g.given[n] && g.count < domain.MaxSecrets {
			g.given[n] = true
			g.count++
			secrets = append(secrets, api.Secret{Name: n, Value: p.Value})
		}
		out[i] = named{Personal: p, name: n, secret: g.given[n]}
	}
	return out, secrets, nil
}

// check is the turn's client.Guard. The runtime masks the values given as
// secrets; one written another way, or past the limit, becomes its mark
// here.
func (g *turnGuard) check(ctx context.Context, text string) (api.GuardAnswer, error) {
	found := domain.FindPersonal(text)
	if len(found) == 0 {
		return api.GuardAnswer{}, nil
	}
	list, secrets, err := g.name(ctx, found, true)
	if err != nil {
		return api.GuardAnswer{}, err
	}
	var b strings.Builder
	last, changed := 0, false
	for _, n := range list {
		if n.secret && text[n.Start:n.End] == n.Value {
			continue // the runtime masks it
		}
		b.WriteString(text[last:n.Start])
		b.WriteString(domain.GuardMark(n.name))
		last, changed = n.End, true
	}
	ans := api.GuardAnswer{Secrets: secrets}
	if changed {
		b.WriteString(text[last:])
		out := b.String()
		ans.Text = &out
	}
	return ans, nil
}

// hide is the turn's HideResult: every value of a tool's JSON becomes its
// mark, a string where it was not in one, so the JSON stays valid.
func (g *turnGuard) hide(ctx context.Context, output []byte, give bool) ([]byte, []api.Secret, error) {
	text := string(output)
	found := domain.FindPersonal(text)
	if len(found) == 0 {
		return output, nil, nil
	}
	list, secrets, err := g.name(ctx, found, give)
	if err != nil {
		return nil, nil, err
	}
	in := jsonStrings(text)
	var b strings.Builder
	last := 0
	for _, n := range list {
		b.WriteString(text[last:n.Start])
		mark := domain.GuardMark(n.name)
		if !in(n.Start) {
			mark = `"` + mark + `"`
		}
		b.WriteString(mark)
		last = n.End
	}
	b.WriteString(text[last:])
	return []byte(b.String()), secrets, nil
}

// jsonStrings says whether a byte of a JSON text is inside a string.
func jsonStrings(text string) func(int) bool {
	inside := make([]bool, len(text))
	open, escaped := false, false
	for i := range len(text) {
		c := text[i]
		switch {
		case escaped:
			escaped = false
		case open && c == '\\':
			escaped = true
		case c == '"':
			open = !open
			continue
		default:
		}
		inside[i] = open
	}
	return func(i int) bool { return i < len(inside) && inside[i] }
}

// hiddenOf are the conversation's hidden values a turn sends as secrets,
// the last seen first, at most room of them. One that does not open is
// left out and logged.
func (s *Agent) hiddenOf(ctx context.Context, conversation uuid.UUID, room int) ([]api.Secret, error) {
	if room <= 0 {
		return nil, nil
	}
	rows, err := s.d.Guard.Hidden(ctx, conversation)
	if err != nil {
		return nil, fmt.Errorf("read the conversation's hidden values: %w", err)
	}
	var out []api.Secret
	for i := range rows {
		if len(out) == room {
			break
		}
		plain, openErr := s.d.Box.Open(rows[i].Value, hiddenAAD(conversation, rows[i].Digest))
		if openErr != nil {
			s.d.Log.WarnContext(ctx, "agent: open a hidden value", "conversation_id", conversation, "name", rows[i].Name, "err", openErr)
			continue
		}
		out = append(out, api.Secret{Name: rows[i].Name, Value: string(plain)})
	}
	return out, nil
}
