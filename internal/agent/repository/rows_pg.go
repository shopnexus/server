package repository

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/postgres"
)

// deleteRow locks the row id with sel, scans it with scan, deletes it with
// del and records e of it, in one transaction; ErrNotFound when it is gone.
func deleteRow[T any](ctx context.Context, db *pgxpool.Pool, what, sel, del string, id uuid.UUID, scan pgx.RowToFunc[T],
	e func(T) audit.Entry,
) error {
	return inTx(ctx, db, "delete "+what, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sel, pgx.StrictNamedArgs{"id": id})
		if err != nil {
			return fmt.Errorf("select %s: %w", what, err)
		}
		row, err := pgx.CollectExactlyOneRow(rows, scan)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("read %s: %w", what, err)
		}
		b := &pgx.Batch{}
		b.Queue(del, pgx.StrictNamedArgs{"id": id}).Fn = postgres.ExecAs("delete "+what, nil)
		audit.Queue(b, e(row))
		return tx.SendBatch(ctx, b).Close()
	})
}

// sweepBundles deletes up to sweepBatch rows of table b older than
// before that unnamed says nothing names, each once drop removed its
// object, and returns their digests.
func sweepBundles(ctx context.Context, db *pgxpool.Pool, table, unnamed string, before time.Time,
	drop func(context.Context, string) error,
) ([]string, error) {
	var gone []string
	var dropErrs []error
	err := inTx(ctx, db, "sweep "+table, func(tx pgx.Tx) error {
		// Locked rows hold off a bump, an upload or a conversation naming
		// them; the second read sees what committed before the locks.
		rows, err := tx.Query(ctx, `SELECT b.digest FROM `+table+` AS b WHERE b.created_at < @before AND `+unnamed+`
ORDER BY b.digest LIMIT @limit FOR UPDATE OF b SKIP LOCKED`, pgx.StrictNamedArgs{"before": before, "limit": sweepBatch})
		if err != nil {
			return fmt.Errorf("lock old bundles: %w", err)
		}
		locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read old bundles: %w", err)
		}
		if len(locked) == 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `SELECT b.digest FROM `+table+` AS b
WHERE b.digest = ANY(@locked) AND b.created_at < @before AND `+unnamed,
			pgx.StrictNamedArgs{"locked": locked, "before": before})
		if err != nil {
			return fmt.Errorf("recheck old bundles: %w", err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read old bundles: %w", err)
		}
		for _, d := range left {
			if err = drop(ctx, d); err != nil {
				dropErrs = append(dropErrs, fmt.Errorf("drop bundle %s: %w", d, err))
				continue
			}
			gone = append(gone, d)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM `+table+` WHERE digest = ANY(@gone)`, pgx.StrictNamedArgs{"gone": gone}); err != nil {
			return fmt.Errorf("delete bundles: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, errors.Join(dropErrs...)
}

// setAgentLink turns the row id of table on or off for a console agent in
// links, whose column names it, and records e when that changed it. A
// turn-on that changed it runs check after, under the agent's row lock.
func setAgentLink(ctx context.Context, db *pgxpool.Pool, what, table, links, column string, agent, id uuid.UUID, on bool,
	check func(pgx.Tx) error, e audit.Entry,
) (bool, error) {
	changed := false
	lock := "FOR SHARE"
	if check != nil {
		lock = "FOR UPDATE"
	}
	err := inTx(ctx, db, "set agent "+what, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM agent.ai_agents WHERE id = @agent AND agent_kind = 'console' `+lock,
			pgx.StrictNamedArgs{"agent": agent}).Scan(&agent); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAgent
		} else if err != nil {
			return fmt.Errorf("lock the agent: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM `+table+` WHERE id = @id FOR SHARE`,
			pgx.StrictNamedArgs{"id": id}).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("read agent %s: %w", what, err)
		}
		q := `DELETE FROM ` + links + ` WHERE agent_id = @agent AND ` + column + ` = @id`
		if on {
			q = `INSERT INTO ` + links + ` (agent_id, ` + column + `) VALUES (@agent, @id) ON CONFLICT DO NOTHING`
		}
		tag, err := tx.Exec(ctx, q, pgx.StrictNamedArgs{"agent": agent, "id": id})
		if err != nil {
			return fmt.Errorf("set agent %s: %w", what, err)
		}
		if changed = tag.RowsAffected() > 0; !changed {
			return nil
		}
		if on && check != nil {
			if err = check(tx); err != nil {
				return err
			}
		}
		b := &pgx.Batch{}
		audit.Queue(b, e)
		return tx.SendBatch(ctx, b).Close()
	})
	return changed, err
}

// Budget is what an agent's skills and plugins may take: List bytes of
// its skill list, and Context bytes of a turn's plugin context (0 leaves
// it unchecked).
type Budget struct {
	List    int
	Context int
}

// listBytes is what the skills and plugins of the agent a take of its
// skill list, a skill's line being "- name: when\n" as skills.CatalogBytes
// counts it; contextBytes is its plugins' accepted context.
const (
	listBytes = `((SELECT COALESCE(sum(octet_length(s.name) + octet_length(s.use_when) + 5), 0)
        FROM agent.skills AS s JOIN agent.ai_agent_skills AS x ON x.skill_id = s.id WHERE x.agent_id = a.id)
    + (SELECT COALESCE(sum(p.catalog_bytes), 0)
        FROM agent.plugins AS p JOIN agent.ai_agent_plugins AS y ON y.plugin_id = p.id WHERE y.agent_id = a.id))`
	contextBytes = `(SELECT COALESCE(sum(p.context_bytes), 0)
        FROM agent.plugins AS p JOIN agent.ai_agent_plugins AS y ON y.plugin_id = p.id WHERE y.agent_id = a.id)`
)

// overBudget is ErrFull, or ErrContextFull, when an agent of agents, a
// query of ids taking args, holds more than b.
func overBudget(ctx context.Context, tx pgx.Tx, agents string, args pgx.StrictNamedArgs, b Budget) error {
	q := pgx.StrictNamedArgs{"max_list": b.List, "max_context": b.Context}
	maps.Copy(q, args)
	var list, extra bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(`+listBytes+` > @max_list), false),
    COALESCE(bool_or(@max_context > 0 AND `+contextBytes+` > @max_context), false)
FROM agent.ai_agents AS a WHERE a.id IN (`+agents+`)`, q).Scan(&list, &extra); err != nil {
		return fmt.Errorf("sum the agents' skill lists: %w", err)
	}
	switch {
	case list:
		return ErrFull
	case extra:
		return ErrContextFull
	default:
		return nil
	}
}

// lockName holds the name of a skill or plugin for the transaction, so an
// install of one and of the other by that name do not both pass.
func lockName(ctx context.Context, tx pgx.Tx, name string) error {
	b := &pgx.Batch{}
	postgres.QueueLock(b, "agent_kit_name", name)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("lock the name: %w", err)
	}
	return nil
}
