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

// readHiddenValue is the read log's tool of a revealed value.
const readHiddenValue = "console_hidden_value"

// RevealHidden reads a value the guard hid from a conversation's agent,
// for a member who may open the conversation, and logs the read.
func (s *Agent) RevealHidden(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name string) (HiddenValue, error) {
	c, err := s.visibleConversation(ctx, caller, conversation)
	if err != nil {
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
	kind, ids := domain.SubjectConversation, []uuid.UUID{conversation}
	if c.SubjectID != nil {
		kind, ids = domain.SubjectKind(c.SubjectKind), []uuid.UUID{*c.SubjectID}
	}
	if err = s.RecordRead(ctx, caller.MemberID, readHiddenValue, kind, ids); err != nil {
		return HiddenValue{}, err
	}
	return HiddenValue{Name: h.Name, Kind: string(h.Kind), Value: string(plain)}, nil
}

// hiddenAAD binds a sealed hidden value to its conversation and digest.
func hiddenAAD(conversation uuid.UUID, digest []byte) []byte {
	return []byte(conversation.String() + "/hidden/" + hex.EncodeToString(digest))
}

// digestOf is a value's keyed hash, of its domain.DigestForm, which finds
// it again in the conversation without its plain text.
func (s *Agent) digestOf(kind domain.PersonalKind, value string) []byte {
	m := hmac.New(sha256.New, s.d.GuardKey)
	m.Write([]byte(string(kind) + "\x00" + domain.DigestForm(kind, value)))
	return m.Sum(nil)
}

// turnGuard hides the personal data a turn's agent reads, under names that
// stay the conversation's. It counts the turn's secrets as the runtime
// does: past domain.MaxSecrets, or under domain.MinSecretBytes, a value is
// only a mark.
type turnGuard struct {
	s            *Agent
	conversation uuid.UUID
	mu           sync.Mutex
	given        map[string]string // the turn's secrets, value by name
}

func (s *Agent) newTurnGuard(conversation uuid.UUID, sent []api.Secret) *turnGuard {
	g := &turnGuard{s: s, conversation: conversation, given: make(map[string]string, len(sent))}
	for _, x := range sent {
		g.given[x.Name] = x.Value
	}
	return g
}

// named is a value found in a text, with its name.
type named struct {
	domain.Personal

	name string
}

// name names the values found in a text. When give, it returns them as
// secrets: those the turn holds again, which the runtime takes once, and
// those it lacks while there is room.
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
	sent := map[string]bool{}
	for i, p := range found {
		n := names[i]
		out[i] = named{Personal: p, name: n}
		if !give || sent[n] {
			continue
		}
		v, ok := g.given[n]
		if !ok && len(g.given) < domain.MaxSecrets && len(p.Value) >= domain.MinSecretBytes {
			v, ok = p.Value, true
			g.given[n] = v
		}
		if ok {
			sent[n] = true
			secrets = append(secrets, api.Secret{Name: n, Value: v})
		}
	}
	return out, secrets, nil
}

// check is the turn's client.Guard. Every value found becomes its mark,
// whether or not the runtime took it as a secret before.
func (g *turnGuard) check(ctx context.Context, text string) (api.GuardAnswer, error) {
	found := domain.FindPersonal(text)
	if len(found) == 0 {
		return api.GuardAnswer{}, nil
	}
	list, secrets, err := g.name(ctx, found, true)
	if err != nil {
		return api.GuardAnswer{}, err
	}
	out := marked(text, list)
	return api.GuardAnswer{Text: &out, Secrets: secrets}, nil
}

// hide is the turn's HideResult: every value in a string of a tool's JSON
// becomes its mark. Numbers and keys stay, so the JSON keeps its types.
func (g *turnGuard) hide(ctx context.Context, output []byte, give bool) ([]byte, []api.Secret, error) {
	text := string(output)
	found := domain.FindPersonalJSON(text)
	if len(found) == 0 {
		return output, nil, nil
	}
	list, secrets, err := g.name(ctx, found, give)
	if err != nil {
		return nil, nil, err
	}
	return []byte(marked(text, list)), secrets, nil
}

// holds says whether text holds a personal value, or the value of one of
// the turn's secrets, as a command's input does once it expands $NAME.
func (g *turnGuard) holds(text string) bool {
	if len(domain.FindPersonal(text)) > 0 {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, v := range g.given {
		if len(v) >= domain.MinSecretBytes && strings.Contains(text, v) {
			return true
		}
	}
	return false
}

// maskPersonal is a tool's JSON with each personal value in a string as a
// mark of its kind alone, such as [hidden: EMAIL]: nothing is named, kept
// or given as a secret.
func maskPersonal(output []byte) []byte {
	text := string(output)
	found := domain.FindPersonalJSON(text)
	if len(found) == 0 {
		return output
	}
	var b strings.Builder
	last := 0
	for _, p := range found {
		b.WriteString(text[last:p.Start])
		b.WriteString(domain.GuardMark(p.Kind.Prefix()))
		last = p.End
	}
	b.WriteString(text[last:])
	return []byte(b.String())
}

// marked is a text with each named value as its mark.
func marked(text string, list []named) string {
	var b strings.Builder
	last := 0
	for _, n := range list {
		b.WriteString(text[last:n.Start])
		b.WriteString(domain.GuardMark(n.name))
		last = n.End
	}
	b.WriteString(text[last:])
	return b.String()
}

// hiddenOf are the conversation's hidden values a turn sends as secrets,
// the last seen first, at most room of them. One too short for a secret
// is left out, and one that does not open is left out and logged.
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
		if len(plain) < domain.MinSecretBytes {
			continue // only ever a mark
		}
		out = append(out, api.Secret{Name: rows[i].Name, Value: string(plain)})
	}
	return out, nil
}
