package memory

import (
	"context"

	"github.com/gerwim/recarto/internal/store"
)

// reinforceLocal preserves the canonical text and adds the new evidence.
// Local edits advance the version even on a coarse or slow wall clock. HTTP
// merges have their own clock and per-session vote reconciliation.
func (e *Engine) reinforceLocal(ctx context.Context, c store.Conn, id string, nm NewMemory, now int64, minConfidence float64) (int64, error) {
	var version int64
	if err := c.QueryRowContext(ctx, `
		UPDATE memories SET reinforcement_count=reinforcement_count+1,
			updated_at=MAX(updated_at+1, ?), pinned=MAX(pinned, ?),
			confidence=MAX(?, MIN(1.0, confidence+0.1))
		WHERE id=? AND status='active' RETURNING updated_at`,
		now, boolToInt(nm.Pinned), minConfidence, id).Scan(&version); err != nil {
		return 0, err
	}

	changed := false
	for _, r := range nm.Refs {
		// An unanchored snapshot or failed resolution must not erase a
		// known hash. Locally observed code revisions replace older hashes.
		result, err := c.ExecContext(ctx, `
			INSERT INTO memory_refs(memory_id,ref_type,ref_value,anchor_hash)
			VALUES (?,?,?,?)
			ON CONFLICT(memory_id,ref_type,ref_value) DO UPDATE SET anchor_hash=excluded.anchor_hash
			WHERE excluded.ref_type IN ('file','symbol') AND excluded.anchor_hash<>''
			  AND memory_refs.anchor_hash<>excluded.anchor_hash`, id, string(r.Type), r.Value, r.AnchorHash)
		if err != nil {
			return 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed = changed || n > 0
	}
	if changed {
		if err := e.refreshRefIndex(ctx, c, id); err != nil {
			return 0, err
		}
	}
	return version, nil
}

// refreshRefIndex keeps new references searchable without copying discarded
// wording from the incoming duplicate or reindexing an anchor-only change.
func (e *Engine) refreshRefIndex(ctx context.Context, c store.Conn, id string) error {
	var title, body, bugExtra, previous string
	if err := c.QueryRowContext(ctx, `
		SELECT title,body,CASE WHEN kind='bug' THEN extra ELSE '' END,search_text
		FROM memories WHERE id=? AND status='active'`, id).
		Scan(&title, &body, &bugExtra, &previous); err != nil {
		return err
	}
	text, err := e.searchTextWithRefs(ctx, c, id, title, body, bugExtra)
	if err != nil || text == previous {
		return err
	}
	if _, err := c.ExecContext(ctx, `UPDATE memories SET search_text=? WHERE id=?`, text, id); err != nil {
		return err
	}
	if err := e.lex.Delete(ctx, c, id); err != nil {
		return err
	}
	return e.lex.Index(ctx, c, id, text)
}
