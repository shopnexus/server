package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	// ErrStale is a docs skill another run changed since it was read.
	ErrStale = errors.New("agent repository: the docs skill moved on")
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

// FixedSkills are the skills a conversation's turns on an agent send.
type FixedSkills struct {
	AgentID uuid.UUID
	Skills  []api.Skill
}

// Skills keeps the org's skills, their uploads and bundles, the agents
// they are on for, and the skills each conversation was fixed with.
type Skills interface { //nolint:interfacebloat // module agent's one store of the skills, as a repository.go store.
	// Skills lists the skills by name; Skill reads one.
	Skills(ctx context.Context) ([]Skill, error)
	Skill(ctx context.Context, id uuid.UUID) (Skill, error)
	// AgentSkills lists the skills agent has on, by name.
	AgentSkills(ctx context.Context, agent uuid.UUID) ([]Skill, error)
	// KeepBundle records b, or bumps its time so a sweep spares it for a
	// while; it comes before the bundle's object is put.
	KeepBundle(ctx context.Context, b SkillBundle) error
	KeepUpload(ctx context.Context, u SkillUpload) error
	Upload(ctx context.Context, id uuid.UUID) (SkillUpload, error)
	DeleteUpload(ctx context.Context, id uuid.UUID) error
	// Install turns an upload into the skill of its name, a new one as id
	// or the next version of the one installed, and deletes the upload.
	// ErrNotFound when the upload is gone; ErrBuiltIn on the docs skill;
	// ErrFull when an agent with it on would hold more than maxList bytes.
	Install(ctx context.Context, upload, id, by uuid.UUID, at time.Time, maxList int, e audit.Entry) (uuid.UUID, error)
	// RemoveSkill deletes an uploaded skill; ErrBuiltIn on the docs skill.
	RemoveSkill(ctx context.Context, id uuid.UUID, e func(Skill) audit.Entry) error
	// SetAgentSkill turns a skill on or off for a console agent and says
	// whether that changed anything; on refuses ErrFull past maxList
	// bytes of the agent's skill list. The entry is written on a change.
	SetAgentSkill(ctx context.Context, agent, skill uuid.UUID, on bool, maxList int, e audit.Entry) (bool, error)
	// DocsDigest is the docs skill's digest, "" before the first.
	DocsDigest(ctx context.Context) (string, error)
	// PutDocs writes the docs skill as s if its digest is still prev ("" for
	// none), else ErrStale. The first one turns on for agent when it fits
	// agent's maxList bytes, and says off when it did not. ErrFull, writing
	// nothing, when an agent with it on would go past maxList.
	PutDocs(ctx context.Context, s Skill, prev string, agent uuid.UUID, maxList int) (off bool, err error)
	// Sweep deletes the uploads made before uploads, then the bundles kept
	// before bundles that nothing names: drop deletes each one's object
	// while its row is locked, and the row goes when drop did.
	Sweep(ctx context.Context, uploads, bundles time.Time, drop func(context.Context, string) error) ([]string, error)
	// FixSkills gives a conversation's turns on agent refs unless they
	// have their skills, and returns those they have.
	FixSkills(ctx context.Context, conversation, agent uuid.UUID, refs []api.Skill) ([]api.Skill, error)
	// ConversationSkills lists the skills a conversation was fixed with,
	// per agent.
	ConversationSkills(ctx context.Context, conversation uuid.UUID) ([]FixedSkills, error)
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

func (s pgSkills) KeepBundle(ctx context.Context, x SkillBundle) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_skill_bundles (digest, size_bytes, created_at) VALUES (@digest, @size, @at)
ON CONFLICT (digest) DO UPDATE SET created_at = excluded.created_at`, pgx.StrictNamedArgs{
		"digest": x.Digest, "size": x.SizeBytes, "at": x.At,
	}); err != nil {
		return fmt.Errorf("upsert agent skill bundle: %w", err)
	}
	return nil
}

func (s pgSkills) KeepUpload(ctx context.Context, u SkillUpload) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO agent_skill_uploads (id, name, skill_version, description, use_when, requires,
    digest, size_bytes, skill_md, files, uploaded_by, uploaded_at)
VALUES (@id, @name, @version, @description, @when, @requires, @digest, @size, @md, @files, @by, @at)
ON CONFLICT (id) DO NOTHING`, pgx.StrictNamedArgs{
		"id": u.ID, "name": u.Name, "version": u.Version, "description": u.Description, "when": u.When,
		"requires": u.Requires, "digest": u.Digest, "size": u.SizeBytes, "md": u.SkillMD, "files": u.Files,
		"by": u.UploadedBy, "at": u.UploadedAt,
	}); err != nil {
		return fmt.Errorf("insert agent skill upload: %w", err)
	}
	return nil
}

// lockAgentsOf locks, in id order, the agents that have the skill named
// name on, and the agents also, so their skill lists change one at a time.
func lockAgentsOf(ctx context.Context, tx pgx.Tx, name string, also []uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT a.id FROM ai_agents AS a
WHERE a.id = ANY(@also) OR a.id IN (SELECT x.agent_id FROM ai_agent_skills AS x JOIN agent_skills AS s ON s.id = x.skill_id
    WHERE s.name = @name)
ORDER BY a.id FOR UPDATE OF a`, pgx.StrictNamedArgs{"name": name, "also": also})
	if err != nil {
		return fmt.Errorf("lock the skill's agents: %w", err)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("lock the skill's agents: %w", err)
	}
	return nil
}

// listFull is ErrFull when an agent with skill on holds a skill list past
// maxList bytes, a line being "- name: when\n" as skills.CatalogBytes counts.
func listFull(ctx context.Context, tx pgx.Tx, skill uuid.UUID, maxList int) error {
	var full bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ai_agent_skills AS x JOIN agent_skills AS s ON s.id = x.skill_id
WHERE x.agent_id IN (SELECT y.agent_id FROM ai_agent_skills AS y WHERE y.skill_id = @skill)
GROUP BY x.agent_id HAVING sum(octet_length(s.name) + octet_length(s.use_when) + 5) > @max)`,
		pgx.StrictNamedArgs{"skill": skill, "max": maxList}).Scan(&full); err != nil {
		return fmt.Errorf("sum the agents' skill lists: %w", err)
	}
	if full {
		return ErrFull
	}
	return nil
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

func (s pgSkills) Install(ctx context.Context, upload, id, by uuid.UUID, at time.Time, maxList int, e audit.Entry) (uuid.UUID, error) {
	var got uuid.UUID
	err := inTx(ctx, s.db, "install agent skill", func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM agent_skill_uploads WHERE id = @upload FOR UPDATE`,
			pgx.StrictNamedArgs{"upload": upload}).Scan(&name); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("lock the upload: %w", err)
		}
		if err := lockAgentsOf(ctx, tx, name, nil); err != nil {
			return err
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
		// A new version's longer line must still fit each agent's list.
		if err = listFull(ctx, tx, got, maxList); err != nil {
			return err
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
		// Shared, so an install of the skill's next version waits or is seen.
		if err := tx.QueryRow(ctx, `SELECT id FROM agent_skills WHERE id = @skill FOR SHARE`,
			pgx.StrictNamedArgs{"skill": skill}).Scan(&skill); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("read agent skill: %w", err)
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

func (s pgSkills) PutDocs(ctx context.Context, k Skill, prev string, agent uuid.UUID, maxList int) (bool, error) {
	off := false
	err := inTx(ctx, s.db, "put the docs skill", func(tx pgx.Tx) error {
		if err := lockAgentsOf(ctx, tx, domain.DocsSkill, []uuid.UUID{agent}); err != nil {
			return err
		}
		args := pgx.StrictNamedArgs{
			"name": domain.DocsSkill, "version": k.Version, "description": k.Description, "when": k.When,
			"requires": k.Requires, "digest": k.Digest, "size": k.SizeBytes, "files": k.FileCount, "at": k.UpdatedAt,
		}
		// Insert the first, or compare and set on the digest read, so an
		// older run never overwrites a newer bundle.
		q := `INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest, size_bytes,
    file_count, skill_source, installed_at, updated_at)
VALUES (@id, @name, @version, @description, @when, @requires, @digest, @size, @files, 'docs', @at, @at)
ON CONFLICT (name) DO NOTHING RETURNING id`
		args["id"] = k.ID
		if prev != "" {
			q = `UPDATE agent_skills SET skill_version = @version, description = @description, use_when = @when,
    requires = @requires, digest = @digest, size_bytes = @size, file_count = @files, updated_at = @at
WHERE name = @name AND skill_source = 'docs' AND digest = @prev RETURNING id`
			delete(args, "id")
			args["prev"] = prev
		}
		var id uuid.UUID
		if err := tx.QueryRow(ctx, q, args).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		} else if err != nil {
			return fmt.Errorf("write the docs skill: %w", err)
		}
		if prev == "" {
			// On only within agent's list; else an admin frees room and turns it on.
			t, err := tx.Exec(ctx, `INSERT INTO ai_agent_skills (agent_id, skill_id)
SELECT @agent, @id WHERE (SELECT COALESCE(sum(octet_length(s.name) + octet_length(s.use_when) + 5), 0)
    FROM agent_skills AS s WHERE s.id = @id
        OR s.id IN (SELECT x.skill_id FROM ai_agent_skills AS x WHERE x.agent_id = @agent)) <= @max
ON CONFLICT DO NOTHING`, pgx.StrictNamedArgs{"agent": agent, "id": id, "max": maxList})
			if err != nil {
				return fmt.Errorf("turn the docs skill on: %w", err)
			}
			off = t.RowsAffected() == 0
		}
		return listFull(ctx, tx, id, maxList)
	})
	return off, err
}

// sweepBatch is the most bundles one sweep deletes.
const sweepBatch = 100

// bundleUnnamed is the condition that nothing names the bundle b.
const bundleUnnamed = `NOT EXISTS (SELECT 1 FROM agent_skills AS s WHERE s.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_skill_uploads AS u WHERE u.digest = b.digest)
    AND NOT EXISTS (SELECT 1 FROM agent_conversation_skills AS c
        WHERE c.skills @> jsonb_build_array(jsonb_build_object('digest', b.digest)))`

func (s pgSkills) Sweep(ctx context.Context, uploads, bundles time.Time, drop func(context.Context, string) error) ([]string, error) {
	if _, err := s.db.Exec(ctx, `DELETE FROM agent_skill_uploads WHERE uploaded_at < @before`,
		pgx.StrictNamedArgs{"before": uploads}); err != nil {
		return nil, fmt.Errorf("delete old agent skill uploads: %w", err)
	}
	var gone []string
	var dropErrs []error
	err := inTx(ctx, s.db, "sweep agent skill bundles", func(tx pgx.Tx) error {
		// Locked rows hold off a bump, an upload or a conversation naming
		// them; the second read sees what committed before the locks.
		rows, err := tx.Query(ctx, `SELECT b.digest FROM agent_skill_bundles AS b WHERE b.created_at < @before AND `+bundleUnnamed+`
ORDER BY b.digest LIMIT @limit FOR UPDATE OF b SKIP LOCKED`, pgx.StrictNamedArgs{"before": bundles, "limit": sweepBatch})
		if err != nil {
			return fmt.Errorf("lock old agent skill bundles: %w", err)
		}
		locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read old agent skill bundles: %w", err)
		}
		if len(locked) == 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `SELECT b.digest FROM agent_skill_bundles AS b
WHERE b.digest = ANY(@locked) AND b.created_at < @before AND `+bundleUnnamed,
			pgx.StrictNamedArgs{"locked": locked, "before": bundles})
		if err != nil {
			return fmt.Errorf("recheck old agent skill bundles: %w", err)
		}
		unnamed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read old agent skill bundles: %w", err)
		}
		for _, d := range unnamed {
			if err = drop(ctx, d); err != nil {
				dropErrs = append(dropErrs, fmt.Errorf("drop bundle %s: %w", d, err))
				continue
			}
			gone = append(gone, d)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM agent_skill_bundles WHERE digest = ANY(@gone)`,
			pgx.StrictNamedArgs{"gone": gone}); err != nil {
			return fmt.Errorf("delete agent skill bundles: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, errors.Join(dropErrs...)
}

func (s pgSkills) FixSkills(ctx context.Context, conversation, agent uuid.UUID, refs []api.Skill) ([]api.Skill, error) {
	var got []api.Skill
	err := inTx(ctx, s.db, "fix the conversation's skills", func(tx pgx.Tx) error {
		// Key-share the bundles, so a sweep cannot delete one the refs name;
		// a ref whose bundle is already gone is left out.
		digests := make([]string, 0, len(refs))
		for i := range refs {
			digests = append(digests, refs[i].Digest)
		}
		rows, err := tx.Query(ctx, `SELECT digest FROM agent_skill_bundles WHERE digest = ANY(@digests) FOR KEY SHARE`,
			pgx.StrictNamedArgs{"digests": digests})
		if err != nil {
			return fmt.Errorf("share the skills' bundles: %w", err)
		}
		kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the skills' bundles: %w", err)
		}
		live := make([]api.Skill, 0, len(refs))
		for i := range refs {
			if slices.Contains(kept, refs[i].Digest) {
				live = append(live, refs[i])
			}
		}
		b, err := json.Marshal(live)
		if err != nil {
			return fmt.Errorf("encode the skills: %w", err)
		}
		return tx.QueryRow(ctx, `WITH fixed AS (
    INSERT INTO agent_conversation_skills (conversation_id, agent_id, skills) VALUES (@conversation, @agent, @skills)
    ON CONFLICT DO NOTHING RETURNING skills)
SELECT COALESCE((SELECT skills FROM fixed), (SELECT skills FROM agent_conversation_skills
    WHERE conversation_id = @conversation AND agent_id = @agent))`,
			pgx.StrictNamedArgs{"conversation": conversation, "agent": agent, "skills": b}).Scan(&got)
	})
	if err != nil {
		return nil, err
	}
	return got, nil
}

func (s pgSkills) ConversationSkills(ctx context.Context, conversation uuid.UUID) ([]FixedSkills, error) {
	rows, err := s.db.Query(ctx, `SELECT agent_id, skills FROM agent_conversation_skills WHERE conversation_id = @conversation
ORDER BY agent_id`, pgx.StrictNamedArgs{"conversation": conversation})
	if err != nil {
		return nil, fmt.Errorf("select the conversation's skills: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FixedSkills, error) {
		var x FixedSkills
		return x, r.Scan(&x.AgentID, &x.Skills)
	})
	if err != nil {
		return nil, fmt.Errorf("read the conversation's skills: %w", err)
	}
	return out, nil
}
