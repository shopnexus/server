package repository_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A value keeps its name in its conversation, a new one takes its kind's
// next number, and the sweep erases a value unseen without freeing its
// name.
func TestHiddenValuesNamedAndErased(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	member, conversation, account := uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	other := uuid.NewV7()
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Lan', 'moderator', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, subject_kind, subject_id, created_at, updated_at, last_activity_at)
VALUES (@c, @m, 'account', @a, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": conversation, "m": member, "a": account, "at": now},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at) VALUES (@c, @m, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": other, "m": member, "at": now},
		},
		{
			// A member's secret from before guard names were kept for the guard.
			`INSERT INTO agent_conversation_secrets (conversation_id, name, value, created_by, created_at) VALUES (@c, 'PHONE_2', 'x', @m, @at)`,
			pgx.StrictNamedArgs{"c": other, "m": member, "at": now},
		},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	g := repository.NewGuard(db)
	v := func(kind domain.PersonalKind, d string) repository.ToHide {
		return repository.ToHide{Kind: kind, Digest: []byte(d), Value: []byte("sealed " + d)}
	}
	names, err := g.NameHidden(ctx, conversation, []repository.ToHide{
		v(domain.PersonalPhone, "p1"), v(domain.PersonalEmail, "e1"), v(domain.PersonalPhone, "p2"), v(domain.PersonalPhone, "p1"),
	}, now)
	if err != nil || !slices.Equal(names, []string{"PHONE_1", "EMAIL_1", "PHONE_2", "PHONE_1"}) {
		t.Fatalf("names %v %v", names, err)
	}
	later := now.Add(time.Hour)
	if names, err = g.NameHidden(ctx, conversation, []repository.ToHide{v(domain.PersonalPhone, "p2"), v(domain.PersonalPhone, "p3")}, later); err != nil ||
		!slices.Equal(names, []string{"PHONE_2", "PHONE_3"}) {
		t.Fatalf("again %v %v", names, err)
	}
	// Another conversation numbers its own, past its member's PHONE_2.
	if names, err = g.NameHidden(ctx, other, []repository.ToHide{v(domain.PersonalPhone, "p1"), v(domain.PersonalPhone, "p2")}, later); err != nil ||
		!slices.Equal(names, []string{"PHONE_1", "PHONE_3"}) {
		t.Fatalf("other %v %v", names, err)
	}

	// Two checks at once give a value one name.
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Go(func() {
			n, nameErr := g.NameHidden(ctx, other, []repository.ToHide{v(domain.PersonalEmail, "race")}, later)
			if nameErr != nil {
				t.Error(nameErr)
				return
			}
			got[i] = n[0]
		})
	}
	wg.Wait()
	if slices.ContainsFunc(got, func(n string) bool { return n != "EMAIL_1" }) {
		t.Fatalf("raced %v", got)
	}

	hidden, err := g.Hidden(ctx, conversation)
	if err != nil || len(hidden) != 4 || hidden[0].SeenAt.Before(later) {
		t.Fatalf("hidden %+v %v", hidden, err)
	}
	if h, valueErr := g.HiddenValue(ctx, conversation, "EMAIL_1"); valueErr != nil || string(h.Value) != "sealed e1" || h.Kind != domain.PersonalEmail {
		t.Fatalf("value %+v %v", h, valueErr)
	}
	counts, err := g.CountHidden(ctx, now)
	if err != nil || counts[domain.PersonalPhone] != 5 || counts[domain.PersonalEmail] != 2 || len(counts) != 2 {
		t.Fatalf("counts %v %v", counts, err)
	}

	// p1 and e1 were last seen at now: the sweep erases them.
	for _, limit := range []int{1, 100} {
		if n, eraseErr := g.EraseHiddenBefore(ctx, now.Add(time.Minute), limit); eraseErr != nil || n != 1 {
			t.Fatalf("erase %d: %d %v", limit, n, eraseErr)
		}
	}
	if _, err = g.HiddenValue(ctx, conversation, "PHONE_1"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("erased value: %v", err)
	}
	// An erased value seen again takes a new name; its old one stays used.
	if names, err = g.NameHidden(ctx, conversation, []repository.ToHide{v(domain.PersonalPhone, "p1")}, later); err != nil || names[0] != "PHONE_4" {
		t.Fatalf("seen again %v %v", names, err)
	}
	if err = g.EraseAccountHidden(ctx, account); err != nil {
		t.Fatal(err)
	}
	if hidden, err = g.Hidden(ctx, conversation); err != nil || len(hidden) != 0 {
		t.Fatalf("after the account's deletion %+v %v", hidden, err)
	}
	if hidden, err = g.Hidden(ctx, other); err != nil || len(hidden) != 3 {
		t.Fatalf("another conversation %+v %v", hidden, err)
	}
	// An erased account's values go from every conversation, twice as once.
	for range 2 {
		if err = g.EraseHiddenDigests(ctx, [][]byte{[]byte("p1"), []byte("race")}); err != nil {
			t.Fatal(err)
		}
	}
	if hidden, err = g.Hidden(ctx, other); err != nil || len(hidden) != 1 || hidden[0].Name != "PHONE_3" {
		t.Fatalf("after erasing by digest %+v %v", hidden, err)
	}
}

// No row is no guardrails set; a set writes its console action.
func TestGuardrailsSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	g := repository.NewGuard(db)
	if _, ok, err := g.Guardrails(ctx); err != nil || ok {
		t.Fatalf("unset %v %v", ok, err)
	}
	member := uuid.NewV7()
	if _, err := db.Exec(ctx, `INSERT INTO console_members (id, email, display_name, console_role, status, password_hash,
    must_change_password, credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Lan', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
		pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now}); err != nil {
		t.Fatal(err)
	}
	for _, hide := range []bool{false, true} {
		if err := g.SetGuardrails(ctx, repository.Guardrails{HidePersonalData: hide, UpdatedBy: member, UpdatedAt: now}, auditOf(member)); err != nil {
			t.Fatal(err)
		}
	}
	x, ok, err := g.Guardrails(ctx)
	if err != nil || !ok || !x.HidePersonalData || x.UpdatedBy != member {
		t.Fatalf("set %+v %v %v", x, ok, err)
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM console_actions WHERE action_kind = 'ai.guardrails'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("actions %d %v", n, err)
	}
}

func auditOf(_ uuid.UUID) audit.Entry {
	return audit.Entry{
		Actor: audit.ByCLI("test"), Action: audit.AIGuardrails, Target: audit.AISettings("guardrails"),
		Details: map[string]any{}, At: now,
	}
}
