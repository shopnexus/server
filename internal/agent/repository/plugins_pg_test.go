package repository_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A review installs once: a stale write_id is a conflict, a server whose
// source an admin's connector has fails the install, and the sweep keeps
// the installed plugin's bundle while it drops an unnamed one.
func TestPluginInstallWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	plugins, connectors := repository.NewPlugins(db), repository.NewConnectors(db)
	member := uuid.NewV7()
	if _, err := db.Exec(ctx, `INSERT INTO console_members (id, email, display_name, console_role, status, password_hash,
    must_change_password, credentials_version, totp_last_step, created_at, updated_at, write_id)
VALUES (@m, @email, 'Minh', 'admin', 'active', 'x', false, 1, 0, @at, @at, @m)`,
		pgx.StrictNamedArgs{"m": member, "email": member.String() + "@console.test", "at": now}); err != nil {
		t.Fatal(err)
	}
	bundle := func(n string) string { return "sha256:" + strings.Repeat(n, 64) }
	for _, d := range []string{"a", "b"} {
		if err := plugins.KeepBundle(ctx, repository.SkillBundle{Digest: bundle(d), SizeBytes: 1, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	review := func() uuid.UUID {
		r := repository.PluginReview{
			ID: uuid.NewV7(), Name: "tickets", Version: "1", Digest: bundle("a"), SizeBytes: 1, FileCount: 1,
			Origin: repository.PluginOrigin{Kind: repository.OriginUpload, File: "tickets.zip"}, CreatedBy: member, CreatedAt: now,
		}
		if err := plugins.KeepReview(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	entry := audit.Entry{Actor: audit.Actor{Kind: audit.ActorMember, MemberID: member, SessionID: uuid.Nil()}, Action: audit.AIPluginInstall, Target: audit.AIPlugin("tickets")}
	p := repository.Plugin{
		ID: uuid.NewV7(), Name: "tickets", Version: "1", Digest: bundle("a"), SizeBytes: 1, FileCount: 1,
		Origin: repository.PluginOrigin{Kind: repository.OriginUpload, File: "tickets.zip"}, Hosts: []string{"api.example.com"},
		Settings: []repository.SettingValue{}, ContextOn: []string{},
		Secrets:      []repository.PluginSecret{{Name: "TOKEN", Sealed: []byte("sealed"), Hint: "5678"}},
		CatalogBytes: 100, ContextBytes: 50, InstalledBy: member, InstalledAt: now, UpdatedAt: now, WriteID: uuid.NewV7(),
	}
	wide := repository.Budget{List: 1 << 20, Context: 1 << 20}
	connector := func(source string) repository.Connector {
		return repository.Connector{
			ID: uuid.NewV7(), Name: "tickets crm", Source: source, URL: "https://mcp.example.com/mcp", Transport: domain.TransportHTTP,
			Status: domain.ConnectorConnected, CheckedAt: now, CreatedBy: member, CreatedAt: now, UpdatedAt: now, WriteID: uuid.NewV7(),
			PluginID: &p.ID, Headers: []repository.ConnectorHeader{{Name: "Authorization", Value: "Bearer ${TOKEN}"}},
		}
	}
	if err := plugins.Install(ctx, review(), p, nil, []repository.Connector{connector("tickets-crm")}, wide, entry); err != nil {
		t.Fatal(err)
	}
	got, err := plugins.PluginNamed(ctx, "tickets")
	if err != nil || got.ID != p.ID || len(got.Secrets) != 1 || string(got.Secrets[0].Sealed) != "sealed" ||
		!slices.Equal(got.Hosts, p.Hosts) {
		t.Fatalf("the plugin %+v %v", got, err)
	}
	all, err := connectors.Connectors(ctx)
	if err != nil || len(all) != 1 || all[0].PluginID == nil || *all[0].PluginID != p.ID || all[0].PluginName != "tickets" ||
		len(all[0].Headers) != 1 {
		t.Fatalf("the plugin's connector %+v %v", all, err)
	}

	stale := uuid.NewV7()
	if err = plugins.Install(ctx, review(), p, &stale, nil, wide, entry); !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("a stale write_id: %v", err)
	}
	admins := repository.Connector{
		ID: uuid.NewV7(), Name: "CRM", Source: "crm", URL: "https://crm.example.com/mcp", Transport: domain.TransportHTTP,
		Status: domain.ConnectorConnected, CheckedAt: now, CreatedBy: member, CreatedAt: now, UpdatedAt: now, WriteID: uuid.NewV7(),
	}
	if err = connectors.CreateConnector(ctx, admins, audit.Entry{
		Actor: entry.Actor, Action: audit.AIConnectorCreate, Target: audit.AIConnector(admins.ID),
	}); err != nil {
		t.Fatal(err)
	}
	if err = plugins.Install(ctx, review(), p, &got.WriteID, []repository.Connector{connector("crm")}, wide, entry); !errors.Is(err, repository.ErrTaken) {
		t.Fatalf("an admin's connector's source: %v", err)
	}

	// On for an agent, its bytes count with the agent's skills'.
	agent := domain.ConsoleAssistant
	if _, err = plugins.SetAgentPlugin(ctx, agent, p.ID, true, repository.Budget{List: 99, Context: 1 << 20}, entry); !errors.Is(err, repository.ErrFull) {
		t.Fatalf("past the skill list: %v", err)
	}
	if _, err = plugins.SetAgentPlugin(ctx, agent, p.ID, true, repository.Budget{List: 1 << 20, Context: 49}, entry); !errors.Is(err, repository.ErrContextFull) {
		t.Fatalf("past the context: %v", err)
	}
	var used int
	if err = db.QueryRow(ctx, `SELECT COALESCE(sum(octet_length(s.name) + octet_length(s.use_when) + 5), 0) FROM agent_skills AS s
JOIN ai_agent_skills AS x ON x.skill_id = s.id WHERE x.agent_id = @a`, pgx.StrictNamedArgs{"a": agent}).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if on, onErr := plugins.SetAgentPlugin(ctx, agent, p.ID, true, repository.Budget{List: used + 100, Context: 50}, entry); onErr != nil || !on {
		t.Fatalf("on within the budget: %v %v", on, onErr)
	}
	skill, skills := uuid.NewV7(), repository.NewSkills(db)
	if err = skills.KeepBundle(ctx, repository.SkillBundle{Digest: bundle("c"), SizeBytes: 1, At: now}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest,
    size_bytes, file_count, skill_source, installed_by, installed_at, updated_at)
VALUES (@id, 'filler', '', 'Filler.', 'Short.', '{}', @d, 1, 1, 'upload', @m, @at, @at)`,
		pgx.StrictNamedArgs{"id": skill, "d": bundle("c"), "m": member, "at": now}); err != nil {
		t.Fatal(err)
	}
	if _, err = skills.SetAgentSkill(ctx, agent, skill, true, used+100+len("filler")+len("Short.")+4, entry); !errors.Is(err, repository.ErrFull) {
		t.Fatalf("a skill past a list the plugin shares: %v", err)
	}
	got, _ = plugins.Plugin(ctx, p.ID)
	bigger := got
	bigger.CatalogBytes, bigger.WriteID = 200, uuid.NewV7()
	if err = plugins.Install(ctx, review(), bigger, &got.WriteID, []repository.Connector{connector("tickets-crm")},
		repository.Budget{List: used + 150, Context: 50}, entry); !errors.Is(err, repository.ErrFull) {
		t.Fatalf("a new version past an agent's list: %v", err)
	}
	if _, err = db.Exec(ctx, `DELETE FROM agent_skills WHERE id = @id`, pgx.StrictNamedArgs{"id": skill}); err != nil {
		t.Fatal(err)
	}

	gone, err := plugins.Sweep(ctx, now.Add(domain.PluginReviewKeptFor), now.Add(time.Minute), func(context.Context, string) error { return nil })
	if err != nil || !slices.Equal(gone, []string{bundle("b")}) {
		t.Fatalf("the sweep dropped %v %v", gone, err)
	}
	if err = plugins.RemovePlugin(ctx, p.ID, func(repository.Plugin) audit.Entry { return entry }); err != nil {
		t.Fatal(err)
	}
	if all, _ = connectors.Connectors(ctx); len(all) != 1 || all[0].ID != admins.ID {
		t.Fatalf("the plugin's connector outlives it: %+v", all)
	}
}
