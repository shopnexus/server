package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/authn"
)

// Sealer seals the conversations' secrets at rest (secret.Box).
type Sealer interface {
	Seal(plain, aad []byte) []byte
	Open(sealed, aad []byte) ([]byte, error)
}

// SecretView is the AgentSecret schema: a secret's name and who gave it,
// never its value.
type SecretView struct {
	Name      string    `json:"name"`
	CreatedBy uuid.UUID `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// secretAAD binds a sealed value to its conversation and name.
func secretAAD(conversation uuid.UUID, name string) []byte {
	return []byte(conversation.String() + "/" + name)
}

// Secrets lists a conversation's secrets, without their values.
func (s *Agent) Secrets(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID) ([]SecretView, error) {
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return nil, err
	}
	rows, err := s.d.Secrets.Secrets(ctx, conversation)
	if err != nil {
		return nil, fmt.Errorf("list the secrets: %w", err)
	}
	out := make([]SecretView, 0, len(rows))
	for i := range rows {
		out = append(out, SecretView{Name: rows[i].Name, CreatedBy: rows[i].CreatedBy, CreatedAt: rows[i].CreatedAt})
	}
	return out, nil
}

// SetSecret gives a conversation's agent a secret, or a new value for one
// of its name. It reaches the next turn; one running does not get it.
func (s *Agent) SetSecret(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name, value string) (SecretView, error) {
	if err := domain.CheckSecret(name, value); err != nil {
		return SecretView{}, err
	}
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return SecretView{}, err
	}
	row := repository.Secret{
		ConversationID: conversation, Name: name, Value: s.d.Box.Seal([]byte(value), secretAAD(conversation, name)),
		CreatedBy: caller.MemberID, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	}
	switch err := s.d.Secrets.PutSecret(ctx, row, domain.MaxSecrets); {
	case errors.Is(err, repository.ErrFull):
		return SecretView{}, domain.ErrSecretsFull
	case err != nil:
		return SecretView{}, fmt.Errorf("store the secret: %w", err)
	}
	return SecretView{Name: name, CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt}, nil
}

// DeleteSecret removes a conversation's secret from its next turns.
func (s *Agent) DeleteSecret(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, name string) error {
	if _, err := s.visibleConversation(ctx, caller, conversation); err != nil {
		return err
	}
	switch err := s.d.Secrets.DeleteSecret(ctx, conversation, name); {
	case errors.Is(err, repository.ErrNotFound):
		return domain.ErrSecretNotFound
	case err != nil:
		return fmt.Errorf("delete the secret: %w", err)
	}
	return nil
}

// secretsOf are a conversation's secrets as a turn sends them: the
// members', then the turn's plugins' (plugins), then the values the guard
// hid. The hidden values, the last seen first, take up to half the room
// the members leave; the plugins half of what is left after them, so
// values found in the turn always keep room. One that does not open under
// the key is left out and logged.
func (s *Agent) secretsOf(ctx context.Context, conversation uuid.UUID, plugins []repository.Plugin) ([]api.Secret, error) {
	rows, err := s.d.Secrets.Secrets(ctx, conversation)
	if err != nil {
		return nil, fmt.Errorf("read the conversation's secrets: %w", err)
	}
	out := make([]api.Secret, 0, len(rows))
	for i := range rows {
		plain, openErr := s.d.Box.Open(rows[i].Value, secretAAD(conversation, rows[i].Name))
		if openErr != nil {
			s.d.Log.WarnContext(ctx, "agent: open a secret", "conversation_id", conversation, "name", rows[i].Name, "err", openErr)
			continue
		}
		out = append(out, api.Secret{Name: rows[i].Name, Value: string(plain)})
	}
	hidden, err := s.hiddenOf(ctx, conversation, (domain.MaxSecrets-len(out))/2)
	if err != nil {
		return nil, err
	}
	out = append(out, s.pluginSecrets(ctx, plugins, slices.Concat(out, hidden), (domain.MaxSecrets-len(out)-len(hidden))/2)...)
	return append(out, hidden...), nil
}
