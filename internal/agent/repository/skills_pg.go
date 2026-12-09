package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres"
)

// The errors of Skills beside ErrNotFound, which is a skill or an upload.
var (
	// ErrNoAgent is an agent that is no console agent.
	ErrNoAgent = errors.New("agent repository: no such console agent")
	// ErrBuiltIn is the docs skill, which the docs job owns.
	ErrBuiltIn = errors.New("agent repository: built-in skill")
)

// Skill is an agent_skills row, with the console agents that have it on.
type Skill struct {
	ID          uuid.UUID
	Name        string
	Version     string
	Description string
	When        string
	Requires    []string
	Digest      string
	SizeBytes   int64
	FileCount   int
	Source      domain.SkillSource
	InstalledBy *uuid.UUID
	InstalledAt time.Time
	UpdatedAt   time.Time
	Agents      []SkillAgent
}

// Ref is the skill as a turn names it.
func (s Skill) Ref() api.Skill {
	return api.Skill{Name: s.Name, Digest: s.Digest, When: s.When, Requires: s.Requires}
}

// SkillAgent is a console agent a skill is on for.
type SkillAgent struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// SkillUpload is an agent_skill_uploads row: a skill kept for review.
type SkillUpload struct {
	ID          uuid.UUID
	Name        string
	Version     string
	Description string
	When        string
	Requires    []string
	Digest      string
	SizeBytes   int64
	SkillMD     string
	Files       []SkillFile
	UploadedBy  uuid.UUID
	UploadedAt  time.Time
}

// SkillFile is one file of an uploaded skill.
type SkillFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// SkillBundle is a bundle kept in the object store, by digest.
type SkillBundle struct {
	Digest    string
	SizeBytes int64
	At        time.Time
}

// Skills keeps the org's skills, their uploads and bundles, the agents
// they are on for, and the skills each conversation was fixed with.
type Skills interface { //nolint:interfacebloat // module agent's one store of the skills, as a repository.go store.
	// Skills lists the skills by name; Skill reads one.
	Skills(ctx context.Context) ([]Skill, error)
	Skill(ctx context.Context, id uuid.UUID) (Skill, error)
	// AgentSkills lists the skills agent has on, by name.
	AgentSkills(ctx context.Context, agent uuid.UUID) ([]Skill, error)
	// KeepUpload records b, or bumps its time, and stores u.
	KeepUpload(ctx context.Context, b SkillBundle, u SkillUpload) error
	Upload(ctx context.Context, id uuid.UUID) (SkillUpload, error)
	DeleteUpload(ctx context.Context, id uuid.UUID) error
	// Install turns an upload into the skill of its name, a new one as id
	// or the next version of the one installed, and deletes the upload.
	// ErrNotFound when the upload is gone; ErrBuiltIn on the docs skill.
	Install(ctx context.Context, upload, id, by uuid.UUID, at time.Time, e audit.Entry) (uuid.UUID, error)
	// RemoveSkill deletes an uploaded skill; ErrBuiltIn on the docs skill.
	RemoveSkill(ctx context.Context, id uuid.UUID, e func(Skill) audit.Entry) error
	// SetAgentSkill turns a skill on or off for a console agent and says
	// whether that changed anything; on refuses ErrFull past maxList
	// bytes of the agent's skill list. The entry is written on a change.
	SetAgentSkill(ctx context.Context, agent, skill uuid.UUID, on bool, maxList int, e audit.Entry) (bool, error)
	// DocsDigest is the docs skill's digest, "" before the first.
	DocsDigest(ctx context.Context) (string, error)
	// PutDocs records b and writes the docs skill as s; the first one is
	// on for agent.
	PutDocs(ctx context.Context, b SkillBundle, s Skill, agent uuid.UUID) error
	// Sweep deletes the uploads made before uploads and the bundles kept
	// before bundles that nothing names, and returns those bundles.
	Sweep(ctx context.Context, uploads, bundles time.Time) ([]string, error)
	// FixSkills gives a conversation refs unless it has its skills, and
	// returns those it has.
	FixSkills(ctx context.Context, conversation uuid.UUID, refs []api.Skill) ([]api.Skill, error)
}

type pgSkills struct{ db *pgxpool.Pool }

// NewSkills keeps the skills on db.
func NewSkills(db *pgxpool.Pool) Skills { return pgSkills{db: db} }

const skillColumns = `s.id, s.name, s.skill_version, s.description, s.use_when, s.requires, s.digest, s.size_bytes,
    s.file_count, s.skill_source, s.installed_by, s.installed_at, s.updated_at,
    COALESCE((SELECT jsonb_agg(jsonb_build_object('id', a.id, 'name', a.display_name) ORDER BY a.display_name)
        FROM ai_agent_skills AS x JOIN ai_agents AS a ON a.id = x.agent_id WHERE x.skill_id = s.id), '[]')`

func scanSkill(r pgx.CollectableRow) (Skill, error) {
	var x Skill
	return x, scanned(r.Scan(&x.ID, &x.Name, &x.Version, &x.Description, &x.When, &x.Requires, &x.Digest, &x.SizeBytes,
		&x.FileCount, &x.Source, &x.InstalledBy, &x.InstalledAt, &x.UpdatedAt, &x.Agents))
}

func (s pgSkills) list(ctx context.Context, where string, args pgx.StrictNamedArgs) ([]Skill, error) {
	rows, err := s.db.Query(ctx, `SELECT `+skillColumns+` FROM agent_skills AS s `+where+` ORDER BY s.name`, args)
	if err != nil {
		return nil, fmt.Errorf("select agent skills: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanSkill)
	if err != nil {
		return nil, fmt.Errorf("read agent skills: %w", err)
	}
	return out, nil
}

func (s pgSkills) Skills(ctx context.Context) ([]Skill, error) {
	return s.list(ctx, "", pgx.StrictNamedArgs{})
}

func (s pgSkills) Skill(ctx context.Context, id uuid.UUID) (Skill, error) {
	out, err := s.list(ctx, "WHERE s.id = @id", pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return Skill{}, err
	}
	if len(out) == 0 {
		return Skill{}, ErrNotFound
	}
	return out[0], nil
}

func (s pgSkills) AgentSkills(ctx context.Context, agent uuid.UUID) ([]Skill, error) {
	return s.list(ctx, "JOIN ai_agent_skills AS on_ ON on_.skill_id = s.id AND on_.agent_id = @agent",
		pgx.StrictNamedArgs{"agent": agent})
}

// queueBundle records a bundle, or bumps its time, so a sweep spares it.
func queueBundle(b *pgx.Batch, x SkillBundle) {
	b.Queue(`INSERT INTO agent_skill_bundles (digest, size_bytes, created_at) VALUES (@digest, @size, @at)
ON CONFLICT (digest) DO UPDATE SET created_at = excluded.created_at`, pgx.StrictNamedArgs{
		"digest": x.Digest, "size": x.SizeBytes, "at": x.At,
	}).Fn = postgres.ExecAs("upsert agent skill bundle", nil)
}

func (s pgSkills) KeepUpload(ctx context.Context, x SkillBundle, u SkillUpload) error {
	b := &pgx.Batch{}
	queueBundle(b, x)
	b.Queue(`INSERT INTO agent_skill_uploads (id, name, skill_version, description, use_when, requires, digest, size_bytes,
    skill_md, files, uploaded_by, uploaded_at)
VALUES (@id, @name, @version, @description, @when, @requires, @digest, @size, @md, @files, @by, @at)
ON CONFLICT (id) DO NOTHING`, pgx.StrictNamedArgs{
		"id": u.ID, "name": u.Name, "version": u.Version, "description": u.Description, "when": u.When,
		"requires": u.Requires, "digest": u.Digest, "size": u.SizeBytes, "md": u.SkillMD, "files": u.Files,
		"by": u.UploadedBy, "at": u.UploadedAt,
	}).Fn = postgres.ExecAs("insert agent skill upload", nil)
	return inTx(ctx, s.db, "keep agent skill upload", func(tx pgx.Tx) error { return tx.SendBatch(ctx, b).Close() })
}

func (s pgSkills) Upload(ctx context.Context, id uuid.UUID) (SkillUpload, error) {
	var u SkillUpload
	err := s.db.QueryRow(ctx, `SELECT id, name, skill_version, description, use_when, requires, digest, size_bytes,
    skill_md, files, uploaded_by, uploaded_at FROM agent_skill_uploads WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).
		Scan(&u.ID, &u.Name, &u.Version, &u.Description, &u.When, &u.Requires, &u.Digest, &u.SizeBytes, &u.SkillMD,
			&u.Files, &u.UploadedBy, &u.UploadedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SkillUpload{}, ErrNotFound
	}
	if err != nil {
		return SkillUpload{}, fmt.Errorf("read agent skill upload: %w", err)
	}
	return u, nil
}

func (s pgSkills) DeleteUpload(ctx context.Context, id uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM agent_skill_uploads WHERE id = @id`, pgx.StrictNamedArgs{"id": id})
	if err != nil {
		return fmt.Errorf("delete agent skill upload: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s pgSkills) Install(ctx context.Context, upload, id, by uuid.UUID, at time.Time, e audit.Entry) (uuid.UUID, error) {
	var got uuid.UUID
	err := inTx(ctx, s.db, "install agent skill", func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM agent_skill_uploads WHERE id = @upload FOR UPDATE`,
			pgx.StrictNamedArgs{"upload": upload}).Scan(&name); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("lock the upload: %w", err)
		}
		err := tx.QueryRow(ctx, `WITH u AS (DELETE FROM agent_skill_uploads WHERE id = @upload RETURNING *)
INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest, size_bytes, file_count,
    skill_source, installed_by, installed_at, updated_at)
SELECT @id, u.name, u.skill_version, u.description, u.use_when, u.requires, u.digest, u.size_bytes,
    jsonb_array_length(u.files), 'upload', @by, @at, @at FROM u
ON CONFLICT (name) DO UPDATE SET skill_version = excluded.skill_version, description = excluded.description,
    use_when = excluded.use_when, requires = excluded.requires, digest = excluded.digest,
    size_bytes = excluded.size_bytes, file_count = excluded.file_count, installed_by = excluded.installed_by,
    installed_at = excluded.installed_at, updated_at = excluded.updated_at
WHERE agent_skills.skill_source = 'upload'
RETURNING id`, pgx.StrictNamedArgs{"upload": upload, "id": id, "by": by, "at": at}).Scan(&got)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBuiltIn
		}
		if err != nil {
			return fmt.Errorf("upsert agent skill: %w", err)
		}
		b := &pgx.Batch{}
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	return got, err
}

func (s pgSkills) RemoveSkill(ctx context.Context, id uuid.UUID, e func(Skill) audit.Entry) error {
	return inTx(ctx, s.db, "remove agent skill", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+skillColumns+` FROM agent_skills AS s WHERE s.id = @id FOR UPDATE OF s`,
			pgx.StrictNamedArgs{"id": id})
		if err != nil {
			return fmt.Errorf("select agent skill: %w", err)
		}
		x, err := pgx.CollectExactlyOneRow(rows, scanSkill)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("read agent skill: %w", err)
		case x.Source != domain.SkillUpload:
			return ErrBuiltIn
		}
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM agent_skills WHERE id = @id`, pgx.StrictNamedArgs{"id": id}).Fn = postgres.ExecAs("delete agent skill", nil)
		audit.Queue(b, e(x))
		return tx.SendBatch(ctx, b).Close()
	})
}

func (s pgSkills) SetAgentSkill(ctx context.Context, agent, skill uuid.UUID, on bool, maxList int, e audit.Entry) (bool, error) {
	changed := false
	err := inTx(ctx, s.db, "set agent skill", func(tx pgx.Tx) error {
		// The agent's row holds its skills, so two turns-on do not both
		// pass the list's size.
		if err := tx.QueryRow(ctx, `SELECT id FROM ai_agents WHERE id = @agent AND agent_kind = 'console' FOR UPDATE`,
			pgx.StrictNamedArgs{"agent": agent}).Scan(&agent); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAgent
		} else if err != nil {
			return fmt.Errorf("lock the agent: %w", err)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_skills WHERE id = @skill)`,
			pgx.StrictNamedArgs{"skill": skill}).Scan(&exists); err != nil {
			return fmt.Errorf("read agent skill: %w", err)
		}
		if !exists {
			return ErrNotFound
		}
		var tag pgconn.CommandTag
		if on {
			// A line is "- name: when\n", as skills.CatalogBytes counts it.
			var used int
			if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(octet_length(s.name) + octet_length(s.use_when) + 5), 0)
FROM agent_skills AS s WHERE s.id = @skill
    OR s.id IN (SELECT x.skill_id FROM ai_agent_skills AS x WHERE x.agent_id = @agent)`,
				pgx.StrictNamedArgs{"skill": skill, "agent": agent}).Scan(&used); err != nil {
				return fmt.Errorf("sum the agent's skill list: %w", err)
			}
			if used > maxList {
				return ErrFull
			}
			t, err := tx.Exec(ctx, `INSERT INTO ai_agent_skills (agent_id, skill_id) VALUES (@agent, @skill) ON CONFLICT DO NOTHING`,
				pgx.StrictNamedArgs{"agent": agent, "skill": skill})
			if err != nil {
				return fmt.Errorf("insert agent skill: %w", err)
			}
			tag = t
		} else {
			t, err := tx.Exec(ctx, `DELETE FROM ai_agent_skills WHERE agent_id = @agent AND skill_id = @skill`,
				pgx.StrictNamedArgs{"agent": agent, "skill": skill})
			if err != nil {
				return fmt.Errorf("delete agent skill: %w", err)
			}
			tag = t
		}
		if changed = tag.RowsAffected() > 0; !changed {
			return nil
		}
		b := &pgx.Batch{}
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	return changed, err
}

func (s pgSkills) DocsDigest(ctx context.Context) (string, error) {
	var digest string
	err := s.db.QueryRow(ctx, `SELECT digest FROM agent_skills WHERE name = @name AND skill_source = 'docs'`,
		pgx.StrictNamedArgs{"name": domain.DocsSkill}).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the docs skill: %w", err)
	}
	return digest, nil
}

func (s pgSkills) PutDocs(ctx context.Context, x SkillBundle, k Skill, agent uuid.UUID) error {
	b := &pgx.Batch{}
	queueBundle(b, x)
	args := pgx.StrictNamedArgs{
		"id": k.ID, "name": domain.DocsSkill, "version": k.Version, "description": k.Description, "when": k.When,
		"requires": k.Requires, "digest": k.Digest, "size": k.SizeBytes, "files": k.FileCount, "at": k.UpdatedAt,
	}
	b.Queue(`INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest, size_bytes,
    file_count, skill_source, installed_at, updated_at)
VALUES (@id, @name, @version, @description, @when, @requires, @digest, @size, @files, 'docs', @at, @at)
ON CONFLICT (name) DO UPDATE SET skill_version = excluded.skill_version, description = excluded.description,
    use_when = excluded.use_when, requires = excluded.requires, digest = excluded.digest,
    size_bytes = excluded.size_bytes, file_count = excluded.file_count, updated_at = excluded.updated_at
WHERE agent_skills.skill_source = 'docs'`, args).Fn = postgres.ExecAs("upsert the docs skill", nil)
	// Only the first docs skill, inserted as id, turns on for agent: a later
	// one keeps the first row's id.
	b.Queue(`INSERT INTO ai_agent_skills (agent_id, skill_id)
SELECT @agent, id FROM agent_skills WHERE id = @id
ON CONFLICT DO NOTHING`, pgx.StrictNamedArgs{"agent": agent, "id": k.ID}).Fn = postgres.ExecAs("turn the docs skill on", nil)
	return inTx(ctx, s.db, "put the docs skill", func(tx pgx.Tx) error { return tx.SendBatch(ctx, b).Close() })
}

func (s pgSkills) Sweep(ctx context.Context, uploads, bundles time.Time) ([]string, error) {
	var gone []string
	err := inTx(ctx, s.db, "sweep agent skills", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_skill_uploads WHERE uploaded_at < @before`,
			pgx.StrictNamedArgs{"before": uploads}); err != nil {
			return fmt.Errorf("delete old agent skill uploads: %w", err)
		}
		rows, err := tx.Query(ctx, `DELETE FROM agent_skill_bundles AS b WHERE b.created_at < @before
    AND NOT EXISTS (SELECT 1 FROM agent_skills AS s WHERE s.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_skill_uploads AS u WHERE u.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_conversations AS c
        WHERE c.skills @> jsonb_build_array(jsonb_build_object('digest', b.digest)))
RETURNING b.digest`, pgx.StrictNamedArgs{"before": bundles})
		if err != nil {
			return fmt.Errorf("delete agent skill bundles: %w", err)
		}
		gone, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read deleted agent skill bundles: %w", err)
		}
		return nil
	})
	return gone, err
}

func (s pgSkills) FixSkills(ctx context.Context, conversation uuid.UUID, refs []api.Skill) ([]api.Skill, error) {
	b, err := json.Marshal(refs)
	if err != nil {
		return nil, fmt.Errorf("encode the skills: %w", err)
	}
	var got []api.Skill
	err = s.db.QueryRow(ctx, `WITH fixed AS (
    UPDATE agent_conversations SET skills = @skills WHERE id = @id AND skills IS NULL RETURNING skills)
SELECT COALESCE((SELECT skills FROM fixed), (SELECT skills FROM agent_conversations WHERE id = @id))`,
		pgx.StrictNamedArgs{"id": conversation, "skills": b}).Scan(&got)
	if err != nil {
		return nil, fmt.Errorf("fix the conversation's skills: %w", err)
	}
	return got, nil
}
