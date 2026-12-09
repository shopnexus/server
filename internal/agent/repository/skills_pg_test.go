package repository_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// The first docs skill is written but stays off for an agent whose skill
// list is full; once on, a version past the list leaves the old one.
func TestDocsSkillPastTheList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	skills := repository.NewSkills(db)
	agent, member, filler := domain.ConsoleAssistant, uuid.NewV7(), uuid.NewV7()
	const maxList = 200
	bundle := func(n string) string { return "sha256:" + strings.Repeat(n, 64) }
	for _, d := range []string{"a", "b", "c", "f"} {
		if err := skills.KeepBundle(ctx, repository.SkillBundle{Digest: bundle(d), SizeBytes: 1, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now},
		},
		{
			// A skill that takes most of the agent's list.
			`INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest, size_bytes, file_count,
    skill_source, installed_by, installed_at, updated_at)
VALUES (@id, 'filler', '', 'Filler.', @when, '{}', @d, 1, 1, 'upload', @m, @at, @at)`,
			pgx.StrictNamedArgs{"id": filler, "when": strings.Repeat("w", 170), "d": bundle("f"), "m": member, "at": now},
		},
		{`INSERT INTO ai_agent_skills (agent_id, skill_id) VALUES (@a, @s)`, pgx.StrictNamedArgs{"a": agent, "s": filler}},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	docs := func(d, when string) repository.Skill {
		return repository.Skill{
			ID: uuid.NewV7(), Name: domain.DocsSkill, Version: d, Description: "Docs.", When: when, Requires: []string{},
			Digest: bundle(d), SizeBytes: 1, FileCount: 1, Source: domain.SkillDocs, InstalledAt: now, UpdatedAt: now,
		}
	}
	off, err := skills.PutDocs(ctx, docs("a", "Use when asked how it works."), "", agent, maxList)
	if err != nil || !off {
		t.Fatalf("the first docs skill past the list: off %v, %v", off, err)
	}
	if digest, _ := skills.DocsDigest(ctx); digest != bundle("a") {
		t.Fatalf("the docs skill was not written: %q", digest)
	}
	if on, _ := skills.AgentSkills(ctx, agent); len(on) != 1 || on[0].Name != "filler" {
		t.Fatalf("the agent's skills %+v", on)
	}

	// An admin frees room and turns it on.
	if _, err = db.Exec(ctx, `UPDATE agent_skills SET use_when = 'Short.' WHERE id = @id`, pgx.StrictNamedArgs{"id": filler}); err != nil {
		t.Fatal(err)
	}
	all, _ := skills.Skills(ctx)
	var id uuid.UUID
	for i := range all {
		if all[i].Name == domain.DocsSkill {
			id = all[i].ID
		}
	}
	entry := audit.Entry{Actor: audit.ByCLI("admin"), Action: audit.AISkillEnable, Target: audit.AISkill(domain.DocsSkill), At: now}
	if changed, setErr := skills.SetAgentSkill(ctx, agent, id, true, maxList, entry); setErr != nil || !changed {
		t.Fatalf("turn the docs skill on: %v %v", changed, setErr)
	}
	if _, err = skills.PutDocs(ctx, docs("b", strings.Repeat("l", 190)), bundle("a"), agent, maxList); !errors.Is(err, repository.ErrFull) {
		t.Fatalf("a version past the list: %v", err)
	}
	if digest, _ := skills.DocsDigest(ctx); digest != bundle("a") {
		t.Fatalf("a refused version replaced the old: %q", digest)
	}
	if off, err = skills.PutDocs(ctx, docs("c", "Use when asked."), bundle("a"), agent, maxList); err != nil || off {
		t.Fatalf("a version that fits: off %v, %v", off, err)
	}
	if _, err = skills.PutDocs(ctx, docs("b", "Use when asked."), bundle("a"), agent, maxList); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("an older run's write: %v", err)
	}
}

// First turns that start together on a new conversation all read the one
// fixed set the first of them wrote.
func TestFixSkillsTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	skills := repository.NewSkills(db)
	member, conversation := uuid.NewV7(), uuid.NewV7()
	for _, q := range []struct {
		sql  string
		args pgx.StrictNamedArgs
	}{
		{
			`INSERT INTO console_members (id, email, display_name, console_role, status, password_hash, must_change_password,
    credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
			pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now},
		},
		{
			`INSERT INTO agent_conversations (id, member_id, created_at, updated_at, last_activity_at) VALUES (@c, @m, @at, @at, @at)`,
			pgx.StrictNamedArgs{"c": conversation, "m": member, "at": now},
		},
	} {
		if _, err := db.Exec(ctx, q.sql, q.args); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := skills.FixSkills(ctx, conversation, domain.ConsoleAssistant, nil, nil)
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Fatalf("a first turn together: %v", err)
		}
	}
}
