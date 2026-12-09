package repository

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/den-agent/den/plugin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres"
)

// ErrNameTaken is a plugin whose name a skill has, or a skill whose name a
// plugin has: a turn holds both in one place.
var ErrNameTaken = errors.New("agent repository: a skill or a plugin has the name")

// ErrContextFull is an agent whose plugins' accepted context would pass
// a turn's.
var ErrContextFull = errors.New("agent repository: the plugins' context is full")

// Marketplace is an agent_plugin_marketplaces row.
type Marketplace struct {
	ID          uuid.UUID
	Repo        string
	Name        string
	Description string
	SHA         string
	Entries     []domain.PluginEntry
	AddedBy     uuid.UUID
	AddedAt     time.Time
	RefreshedBy *uuid.UUID
	RefreshedAt time.Time
	WriteID     uuid.UUID
}

// PluginOrigin is where a plugin's files came from: a marketplace's entry
// (its repo, path and commit) or an admin's upload (its file).
type PluginOrigin struct {
	Kind          string     `json:"kind"`
	MarketplaceID *uuid.UUID `json:"marketplace_id,omitempty"`
	Marketplace   string     `json:"marketplace,omitempty"`
	Repo          string     `json:"repo,omitempty"`
	Path          string     `json:"path,omitempty"`
	SHA           string     `json:"sha,omitempty"`
	File          string     `json:"file,omitempty"`
}

// The kinds of a PluginOrigin.
const (
	OriginMarketplace = "marketplace"
	OriginUpload      = "upload"
)

// PluginReview is an agent_plugin_reviews row: a plugin as read, kept for
// an admin's review.
type PluginReview struct {
	ID          uuid.UUID
	Name        string
	Version     string
	Description string
	Digest      string
	SizeBytes   int64
	FileCount   int
	Plugin      plugin.Plugin
	Origin      PluginOrigin
	CreatedBy   uuid.UUID
	CreatedAt   time.Time
}

// Plugin is an agent_plugins row, with its secrets, sealed, and the
// console agents that have it on.
type Plugin struct {
	ID          uuid.UUID
	Name        string
	Version     string
	Description string
	Digest      string
	SizeBytes   int64
	FileCount   int
	Plugin      plugin.Plugin
	Origin      PluginOrigin
	Hosts       []string
	Settings    []SettingValue
	ContextOn   []string
	// CatalogBytes and ContextBytes are what it takes of an agent's skill
	// list and of a turn's context, its accepted context.
	CatalogBytes int
	ContextBytes int
	Secrets      []PluginSecret
	InstalledBy  uuid.UUID
	InstalledAt  time.Time
	UpdatedBy    *uuid.UUID
	UpdatedAt    time.Time
	WriteID      uuid.UUID
	Agents       []SkillAgent
}

// SettingValue is the value an admin gave a plugin's setting.
type SettingValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PluginSecret is a plugin's secret, sealed to the plugin and its name.
type PluginSecret struct {
	Name   string `json:"name"`
	Sealed []byte `json:"sealed"`
	Hint   string `json:"hint"`
}

// Plugins keeps the plugin marketplaces, the reviews of plugins and their
// bundles, the org's plugins with their secrets and the agents they are
// on for.
type Plugins interface { //nolint:interfacebloat // module agent's one store of the plugins, as a repository.go store.
	// Marketplaces lists the marketplaces by repo; Marketplace reads one,
	// or ErrNotFound.
	Marketplaces(ctx context.Context) ([]Marketplace, error)
	Marketplace(ctx context.Context, id uuid.UUID) (Marketplace, error)
	// AddMarketplace stores m and e; ErrTaken on a repo added already.
	AddMarketplace(ctx context.Context, m Marketplace, e audit.Entry) error
	// SaveMarketplace writes m over the row read with readWriteID, which
	// m's WriteID replaces, and e; ErrConflict when it changed or is gone.
	SaveMarketplace(ctx context.Context, m Marketplace, readWriteID uuid.UUID, e audit.Entry) error
	// RemoveMarketplace deletes one with the entry e makes of it, or
	// ErrNotFound; the plugins installed from it stay.
	RemoveMarketplace(ctx context.Context, id uuid.UUID, e func(Marketplace) audit.Entry) error
	// KeepBundle records b, or bumps its time so a sweep spares it for a
	// while; it comes before the bundle's object is put.
	KeepBundle(ctx context.Context, b SkillBundle) error
	KeepReview(ctx context.Context, r PluginReview) error
	// Review reads one, or ErrNotFound; DeleteReview deletes one.
	Review(ctx context.Context, id uuid.UUID) (PluginReview, error)
	DeleteReview(ctx context.Context, id uuid.UUID) error
	// Plugins lists the plugins by name; Plugin reads one, PluginNamed
	// the one of a name, or ErrNotFound.
	Plugins(ctx context.Context) ([]Plugin, error)
	Plugin(ctx context.Context, id uuid.UUID) (Plugin, error)
	PluginNamed(ctx context.Context, name string) (Plugin, error)
	// AgentPlugins lists the plugins agent has on, by name.
	AgentPlugins(ctx context.Context, agent uuid.UUID) ([]Plugin, error)
	// Install turns a review into p, the plugin of its name: new when
	// readWriteID is nil, else over the one read with it, keeping its
	// agents. Its secrets become p's, and its connectors exactly those
	// given, by source. It deletes the review. ErrNotFound when the review
	// is gone; ErrConflict when the plugin of the name changed; ErrTaken
	// when another's connector has a source; ErrNameTaken on a skill's name;
	// ErrFull or ErrContextFull when an agent with it on would pass budget.
	Install(ctx context.Context, review uuid.UUID, p Plugin, readWriteID *uuid.UUID, connectors []Connector, budget Budget,
		e audit.Entry) error
	// SavePlugin writes p's hosts, settings, contexts and secrets over the
	// row read with readWriteID, and connectors, p's, as they were probed
	// anew; ErrConflict when it changed or is gone; ErrContextFull when an
	// agent with it on would pass budget's context.
	SavePlugin(ctx context.Context, p Plugin, readWriteID uuid.UUID, connectors []Connector, budget Budget, e audit.Entry) error
	// RemovePlugin deletes one, its connectors with it, and the entry e
	// makes of it; ErrNotFound.
	RemovePlugin(ctx context.Context, id uuid.UUID, e func(Plugin) audit.Entry) error
	// SetAgentPlugin turns a plugin on or off for a console agent and says
	// whether that changed anything; the entry is written on a change.
	// ErrNoAgent, or ErrNotFound for the plugin; on refuses ErrFull or
	// ErrContextFull past budget, its skills and plugins together.
	SetAgentPlugin(ctx context.Context, agent, plugin uuid.UUID, on bool, budget Budget, e audit.Entry) (bool, error)
	// Sweep deletes the reviews made before reviews, then the bundles kept
	// before bundles that nothing names, as Skills.Sweep does.
	Sweep(ctx context.Context, reviews, bundles time.Time, drop func(context.Context, string) error) ([]string, error)
}

type pgPlugins struct{ db *pgxpool.Pool }

// NewPlugins keeps the plugins on db.
func NewPlugins(db *pgxpool.Pool) Plugins { return pgPlugins{db: db} }

const marketplaceColumns = `id, repo, display_name, description, commit_sha, entries, added_by, added_at, refreshed_by,
    refreshed_at, write_id`

func scanMarketplace(r pgx.CollectableRow) (Marketplace, error) {
	var m Marketplace
	return m, scanned(r.Scan(&m.ID, &m.Repo, &m.Name, &m.Description, &m.SHA, &m.Entries, &m.AddedBy, &m.AddedAt,
		&m.RefreshedBy, &m.RefreshedAt, &m.WriteID))
}

func (s pgPlugins) Marketplaces(ctx context.Context) ([]Marketplace, error) {
	rows, err := s.db.Query(ctx, `SELECT `+marketplaceColumns+` FROM agent_plugin_marketplaces ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("select plugin marketplaces: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanMarketplace)
	if err != nil {
		return nil, fmt.Errorf("read plugin marketplaces: %w", err)
	}
	return out, nil
}

func (s pgPlugins) Marketplace(ctx context.Context, id uuid.UUID) (Marketplace, error) {
	rows, err := s.db.Query(ctx, `SELECT `+marketplaceColumns+` FROM agent_plugin_marketplaces WHERE id = @id`,
		pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return Marketplace{}, fmt.Errorf("select plugin marketplace: %w", err)
	}
	m, err := pgx.CollectExactlyOneRow(rows, scanMarketplace)
	if errors.Is(err, pgx.ErrNoRows) {
		return Marketplace{}, ErrNotFound
	}
	if err != nil {
		return Marketplace{}, fmt.Errorf("read plugin marketplace: %w", err)
	}
	return m, nil
}

func marketplaceArgs(m Marketplace) pgx.StrictNamedArgs {
	return pgx.StrictNamedArgs{
		"id": m.ID, "repo": m.Repo, "name": m.Name, "description": m.Description, "sha": m.SHA,
		"entries": nonNil(m.Entries), "added_by": m.AddedBy, "added_at": m.AddedAt, "refreshed_by": m.RefreshedBy,
		"refreshed_at": m.RefreshedAt, "write_id": m.WriteID,
	}
}

func (s pgPlugins) AddMarketplace(ctx context.Context, m Marketplace, e audit.Entry) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`INSERT INTO agent_plugin_marketplaces (`+marketplaceColumns+`)
VALUES (@id, @repo, @name, @description, @sha, @entries, @added_by, @added_at, @refreshed_by, @refreshed_at, @write_id)
ON CONFLICT (id) DO NOTHING`, marketplaceArgs(m)).Fn = taken("insert plugin marketplace")
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("add plugin marketplace: %w", err)
	}
	return nil
}

func (s pgPlugins) SaveMarketplace(ctx context.Context, m Marketplace, readWriteID uuid.UUID, e audit.Entry) error {
	args := marketplaceArgs(m)
	for _, k := range []string{"repo", "added_by", "added_at"} {
		delete(args, k)
	}
	args["read_write_id"] = readWriteID
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`UPDATE agent_plugin_marketplaces SET display_name = @name, description = @description, commit_sha = @sha,
    entries = @entries, refreshed_by = @refreshed_by, refreshed_at = @refreshed_at, write_id = @write_id
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)`, args).Fn = postgres.ExecAs("update plugin marketplace", ErrConflict)
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("save plugin marketplace: %w", err)
	}
	return nil
}

func (s pgPlugins) RemoveMarketplace(ctx context.Context, id uuid.UUID, e func(Marketplace) audit.Entry) error {
	return deleteRow(ctx, s.db, "plugin marketplace", `SELECT `+marketplaceColumns+` FROM agent_plugin_marketplaces WHERE id = @id FOR UPDATE`,
		`DELETE FROM agent_plugin_marketplaces WHERE id = @id`, id, scanMarketplace, e)
}

func (s pgPlugins) KeepBundle(ctx context.Context, x SkillBundle) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_plugin_bundles (digest, size_bytes, created_at) VALUES (@digest, @size, @at)
ON CONFLICT (digest) DO UPDATE SET created_at = excluded.created_at`, pgx.StrictNamedArgs{
		"digest": x.Digest, "size": x.SizeBytes, "at": x.At,
	}); err != nil {
		return fmt.Errorf("upsert plugin bundle: %w", err)
	}
	return nil
}

func (s pgPlugins) KeepReview(ctx context.Context, r PluginReview) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_plugin_reviews (id, name, plugin_version, description, digest, size_bytes,
    file_count, plugin, plugin_source, created_by, created_at)
VALUES (@id, @name, @version, @description, @digest, @size, @files, @plugin, @source, @by, @at)
ON CONFLICT (id) DO NOTHING`, pgx.StrictNamedArgs{
		"id": r.ID, "name": r.Name, "version": r.Version, "description": r.Description, "digest": r.Digest,
		"size": r.SizeBytes, "files": r.FileCount, "plugin": r.Plugin, "source": r.Origin, "by": r.CreatedBy, "at": r.CreatedAt,
	}); err != nil {
		return fmt.Errorf("insert plugin review: %w", err)
	}
	return nil
}

func (s pgPlugins) Review(ctx context.Context, id uuid.UUID) (PluginReview, error) {
	var r PluginReview
	err := s.db.QueryRow(ctx, `SELECT id, name, plugin_version, description, digest, size_bytes, file_count, plugin,
    plugin_source, created_by, created_at FROM agent_plugin_reviews WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).
		Scan(&r.ID, &r.Name, &r.Version, &r.Description, &r.Digest, &r.SizeBytes, &r.FileCount, &r.Plugin, &r.Origin,
			&r.CreatedBy, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PluginReview{}, ErrNotFound
	}
	if err != nil {
		return PluginReview{}, fmt.Errorf("read plugin review: %w", err)
	}
	return r, nil
}

func (s pgPlugins) DeleteReview(ctx context.Context, id uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM agent_plugin_reviews WHERE id = @id`, pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return fmt.Errorf("delete plugin review: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const pluginColumns = `p.id, p.name, p.plugin_version, p.description, p.digest, p.size_bytes, p.file_count, p.plugin,
    p.plugin_source, p.allowed_hosts, p.setting_values, p.context_on, p.catalog_bytes, p.context_bytes,
    COALESCE((SELECT jsonb_agg(jsonb_build_object('name', x.name, 'sealed', encode(x.value_sealed, 'base64'),
        'hint', x.value_hint) ORDER BY x.name) FROM agent_plugin_secrets AS x WHERE x.plugin_id = p.id), '[]'),
    p.installed_by, p.installed_at, p.updated_by, p.updated_at, p.write_id,
    COALESCE((SELECT jsonb_agg(jsonb_build_object('id', a.id, 'name', a.display_name) ORDER BY a.display_name)
        FROM ai_agent_plugins AS x JOIN ai_agents AS a ON a.id = x.agent_id WHERE x.plugin_id = p.id), '[]')`

func scanPlugin(r pgx.CollectableRow) (Plugin, error) {
	var p Plugin
	return p, scanned(r.Scan(&p.ID, &p.Name, &p.Version, &p.Description, &p.Digest, &p.SizeBytes, &p.FileCount, &p.Plugin,
		&p.Origin, &p.Hosts, &p.Settings, &p.ContextOn, &p.CatalogBytes, &p.ContextBytes, &p.Secrets, &p.InstalledBy, &p.InstalledAt, &p.UpdatedBy,
		&p.UpdatedAt, &p.WriteID, &p.Agents))
}

func (s pgPlugins) list(ctx context.Context, where string, args pgx.StrictNamedArgs) ([]Plugin, error) {
	rows, err := s.db.Query(ctx, `SELECT `+pluginColumns+` FROM agent_plugins AS p `+where+` ORDER BY p.name`, args)
	if err != nil {
		return nil, fmt.Errorf("select agent plugins: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanPlugin)
	if err != nil {
		return nil, fmt.Errorf("read agent plugins: %w", err)
	}
	return out, nil
}

func (s pgPlugins) one(ctx context.Context, where string, args pgx.StrictNamedArgs) (Plugin, error) {
	out, err := s.list(ctx, where, args)
	if err != nil {
		return Plugin{}, err
	}
	if len(out) == 0 {
		return Plugin{}, ErrNotFound
	}
	return out[0], nil
}

func (s pgPlugins) Plugins(ctx context.Context) ([]Plugin, error) {
	return s.list(ctx, "", pgx.StrictNamedArgs{})
}

func (s pgPlugins) Plugin(ctx context.Context, id uuid.UUID) (Plugin, error) {
	return s.one(ctx, "WHERE p.id = @id", pgx.StrictNamedArgs{"id": id})
}

func (s pgPlugins) PluginNamed(ctx context.Context, name string) (Plugin, error) {
	return s.one(ctx, "WHERE p.name = @name", pgx.StrictNamedArgs{"name": name})
}

func (s pgPlugins) AgentPlugins(ctx context.Context, agent uuid.UUID) ([]Plugin, error) {
	return s.list(ctx, "JOIN ai_agent_plugins AS on_ ON on_.plugin_id = p.id AND on_.agent_id = @agent",
		pgx.StrictNamedArgs{"agent": agent})
}

func pluginArgs(p Plugin) pgx.StrictNamedArgs {
	return pgx.StrictNamedArgs{
		"id": p.ID, "name": p.Name, "version": p.Version, "description": p.Description, "digest": p.Digest,
		"size": p.SizeBytes, "files": p.FileCount, "plugin": p.Plugin, "source": p.Origin, "hosts": nonNil(p.Hosts),
		"settings": nonNil(p.Settings), "context_on": nonNil(p.ContextOn), "catalog_bytes": p.CatalogBytes,
		"context_bytes": p.ContextBytes, "installed_by": p.InstalledBy,
		"installed_at": p.InstalledAt, "updated_by": p.UpdatedBy, "updated_at": p.UpdatedAt, "write_id": p.WriteID,
	}
}

// queueSecrets queues the replacement of plugin's secrets by secrets.
func queueSecrets(b *pgx.Batch, owner uuid.UUID, secrets []PluginSecret) {
	names, sealed, hints := make([]string, 0, len(secrets)), make([][]byte, 0, len(secrets)), make([]string, 0, len(secrets))
	for _, x := range secrets {
		names, sealed, hints = append(names, x.Name), append(sealed, x.Sealed), append(hints, x.Hint)
	}
	b.Queue(`DELETE FROM agent_plugin_secrets WHERE plugin_id = @plugin`, pgx.StrictNamedArgs{"plugin": owner}).Fn = postgres.ExecAs("delete plugin secrets", nil)
	b.Queue(`INSERT INTO agent_plugin_secrets (plugin_id, name, value_sealed, value_hint)
SELECT @plugin, n, v, h FROM unnest(@names::text[], @sealed::bytea[], @hints::text[]) AS x (n, v, h)`,
		pgx.StrictNamedArgs{"plugin": owner, "names": names, "sealed": sealed, "hints": hints}).Fn = postgres.ExecAs("insert plugin secrets", nil)
}

func (s pgPlugins) Install(ctx context.Context, review uuid.UUID, p Plugin, readWriteID *uuid.UUID, connectors []Connector,
	budget Budget, e audit.Entry,
) error {
	return inTx(ctx, s.db, "install agent plugin", func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(ctx, `DELETE FROM agent_plugin_reviews WHERE id = @review RETURNING name`,
			pgx.StrictNamedArgs{"review": review}).Scan(&name); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("delete the review: %w", err)
		}
		if err := lockName(ctx, tx, p.Name); err != nil {
			return err
		}
		if err := lockPluginAgents(ctx, tx, p.ID); err != nil {
			return err
		}
		var clash bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_skills WHERE name = @name)`,
			pgx.StrictNamedArgs{"name": p.Name}).Scan(&clash); err != nil {
			return fmt.Errorf("read the skills' names: %w", err)
		}
		if clash {
			return ErrNameTaken
		}
		args := pluginArgs(p)
		q := `INSERT INTO agent_plugins (id, name, plugin_version, description, digest, size_bytes, file_count, plugin,
    plugin_source, allowed_hosts, setting_values, context_on, catalog_bytes, context_bytes, installed_by, installed_at,
    updated_by, updated_at, write_id)
VALUES (@id, @name, @version, @description, @digest, @size, @files, @plugin, @source, @hosts, @settings, @context_on,
    @catalog_bytes, @context_bytes, @installed_by, @installed_at, @updated_by, @updated_at, @write_id)
ON CONFLICT DO NOTHING`
		if readWriteID != nil {
			q = `UPDATE agent_plugins SET plugin_version = @version, description = @description, digest = @digest,
    size_bytes = @size, file_count = @files, plugin = @plugin, plugin_source = @source, allowed_hosts = @hosts,
    setting_values = @settings, context_on = @context_on, catalog_bytes = @catalog_bytes,
    context_bytes = @context_bytes, installed_by = @installed_by, installed_at = @installed_at,
    updated_by = @updated_by, updated_at = @updated_at, write_id = @write_id
WHERE id = @id AND name = @name AND write_id = @read_write_id`
			args["read_write_id"] = *readWriteID
		}
		b := &pgx.Batch{}
		b.Queue(q, args).Fn = postgres.ExecAs("write agent plugin", ErrConflict)
		queueSecrets(b, p.ID, p.Secrets)
		queueConnectors(b, p.ID, connectors)
		audit.Queue(b, e)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err //nolint:wrapcheck // inTx wraps it
		}
		// A new version must still fit each agent that has it on.
		return overBudget(ctx, tx, pluginAgents, pgx.StrictNamedArgs{"plugin": p.ID}, budget)
	})
}

// pluginAgents is the agents that have the plugin @plugin on.
const pluginAgents = `SELECT agent_id FROM ai_agent_plugins WHERE plugin_id = @plugin`

// lockPluginAgents locks the agents with the plugin id on, as a turn-on
// does, so the sums of their lists hold until commit.
func lockPluginAgents(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT a.id FROM ai_agents AS a WHERE a.id IN (`+pluginAgents+`) ORDER BY a.id FOR UPDATE OF a`,
		pgx.StrictNamedArgs{"plugin": id})
	if err != nil {
		return fmt.Errorf("lock the plugin's agents: %w", err)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("lock the plugin's agents: %w", err)
	}
	return nil
}

// queueConnectors queues making connectors the plugin's: others of it are
// deleted, each given one is written by its source. One whose source an
// admin's connector or another plugin's has fails the batch with ErrTaken.
func queueConnectors(b *pgx.Batch, owner uuid.UUID, connectors []Connector) {
	sources := make([]string, 0, len(connectors))
	for i := range connectors {
		sources = append(sources, connectors[i].Source)
	}
	b.Queue(`DELETE FROM agent_connectors WHERE plugin_id = @plugin AND NOT source_name = ANY(@sources)`,
		pgx.StrictNamedArgs{"plugin": owner, "sources": sources}).Fn = postgres.ExecAs("delete plugin connectors", nil)
	for i := range connectors {
		args := connectorArgs(connectors[i])
		args["plugin"], args["headers"] = owner, nonNil(connectors[i].Headers)
		b.Queue(`INSERT INTO agent_connectors (id, display_name, source_name, url, transport, token_sealed, token_hint,
    header_name, tools, skipped, tools_off, tools_background, connect_status, connect_error, checked_at, created_by,
    created_at, updated_by, updated_at, write_id, plugin_id, headers)
VALUES (@id, @name, @source, @url, @transport, @token, @hint, @header, @tools, @skipped, @off, @background, @status,
    @error, @checked, @created_by, @created_at, @updated_by, @updated_at, @write_id, @plugin, @headers)
ON CONFLICT (source_name) DO UPDATE SET display_name = excluded.display_name, url = excluded.url,
    transport = excluded.transport, headers = excluded.headers, tools = excluded.tools, skipped = excluded.skipped,
    tools_off = excluded.tools_off, tools_background = excluded.tools_background,
    connect_status = excluded.connect_status, connect_error = excluded.connect_error,
    checked_at = excluded.checked_at, updated_by = excluded.updated_by, updated_at = excluded.updated_at,
    write_id = excluded.write_id
WHERE agent_connectors.plugin_id = excluded.plugin_id`, args).Fn = postgres.ExecAs("write plugin connector", ErrTaken)
	}
}

func (s pgPlugins) SavePlugin(ctx context.Context, p Plugin, readWriteID uuid.UUID, connectors []Connector, budget Budget,
	e audit.Entry,
) error {
	args := pluginArgs(p)
	args["read_write_id"] = readWriteID
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockPluginAgents(ctx, tx, p.ID); err != nil {
			return err
		}
		b := &pgx.Batch{}
		b.Queue(`UPDATE agent_plugins SET allowed_hosts = @hosts, setting_values = @settings, context_on = @context_on,
    context_bytes = @context_bytes, updated_by = @updated_by, updated_at = @updated_at, write_id = @write_id
WHERE id = @id AND (write_id = @read_write_id OR write_id = @write_id)`, pgx.StrictNamedArgs{
			"id": args["id"], "hosts": args["hosts"], "settings": args["settings"], "context_on": args["context_on"],
			"context_bytes": args["context_bytes"], "updated_by": args["updated_by"], "updated_at": args["updated_at"],
			"write_id": args["write_id"], "read_write_id": readWriteID,
		}).Fn = postgres.ExecAs("update agent plugin", ErrConflict)
		queueSecrets(b, p.ID, p.Secrets)
		queueConnectors(b, p.ID, connectors)
		audit.Queue(b, e)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		// Accepted context must still fit each agent that has it on.
		return overBudget(ctx, tx, pluginAgents, pgx.StrictNamedArgs{"plugin": p.ID}, Budget{Context: budget.Context})
	})
	if err != nil {
		return fmt.Errorf("save agent plugin: %w", err)
	}
	return nil
}

func (s pgPlugins) RemovePlugin(ctx context.Context, id uuid.UUID, e func(Plugin) audit.Entry) error {
	return deleteRow(ctx, s.db, "agent plugin", `SELECT `+pluginColumns+` FROM agent_plugins AS p WHERE p.id = @id FOR UPDATE OF p`,
		`DELETE FROM agent_plugins WHERE id = @id`, id, scanPlugin, e)
}

func (s pgPlugins) SetAgentPlugin(ctx context.Context, agent, id uuid.UUID, on bool, budget Budget, e audit.Entry) (bool, error) {
	return setAgentLink(ctx, s.db, "plugin", "agent_plugins", "ai_agent_plugins", "plugin_id", agent, id, on,
		func(tx pgx.Tx) error {
			return overBudget(ctx, tx, `@agent::uuid`, pgx.StrictNamedArgs{"agent": agent}, budget)
		}, e)
}

// pluginBundleUnnamed is the condition that nothing names the bundle b.
const pluginBundleUnnamed = `NOT EXISTS (SELECT 1 FROM agent_plugins AS p WHERE p.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_plugin_reviews AS r WHERE r.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_conversation_skills AS c
        WHERE c.plugins @> jsonb_build_array(jsonb_build_object('digest', b.digest)))`

func (s pgPlugins) Sweep(ctx context.Context, reviews, bundles time.Time, drop func(context.Context, string) error) ([]string, error) {
	if _, err := s.db.Exec(ctx, `DELETE FROM agent_plugin_reviews WHERE created_at < @before`,
		pgx.StrictNamedArgs{"before": reviews}); err != nil {
		return nil, fmt.Errorf("delete old plugin reviews: %w", err)
	}
	return sweepBundles(ctx, s.db, "agent_plugin_bundles", pluginBundleUnnamed, bundles, drop)
}
