package memory

import (
	"context"
	"sort"
	"strings"
)

// memoriesForCodeByKinds returns active, branch-visible memories of any of the
// given kinds that reference any of the given files or symbols, most-recently-
// updated first. It is the shared engine of the just-in-time surfacing helpers
// (BugsForCode, TodosForCode, GuidanceForCode): a memory anchored to a file/symbol
// reappears the moment that code is touched.
func (e *Engine) memoriesForCodeByKinds(ctx context.Context, branch string, kinds []Kind, files, symbols []string) ([]*Record, error) {
	if (len(files) == 0 && len(symbols) == 0) || len(kinds) == 0 {
		return nil, nil
	}
	kindPlaceholders := strings.Repeat("?,", len(kinds))
	kindPlaceholders = kindPlaceholders[:len(kindPlaceholders)-1]

	idset := map[string]bool{}
	const chunkSize = 400
	queryRefs := func(refType RefType, vals []string) error {
		for start := 0; start < len(vals); start += chunkSize {
			end := start + chunkSize
			if end > len(vals) {
				end = len(vals)
			}
			chunk := vals[start:end]
			valPlaceholders := strings.Repeat("?,", len(chunk))
			valPlaceholders = valPlaceholders[:len(valPlaceholders)-1]

			args := make([]any, 0, 1+len(chunk)+len(kinds)+1)
			args = append(args, string(refType))
			for _, v := range chunk {
				args = append(args, v)
			}
			for _, k := range kinds {
				args = append(args, string(k))
			}
			args = append(args, branch)

			extraWhere := ""
			if refType == RefSymbol && len(files) > 0 {
				extraWhere = ` AND NOT EXISTS (
				    SELECT 1 FROM memory_refs rf
				     WHERE rf.memory_id = m.id AND rf.ref_type = 'file'
				)`
			}
			rows, err := e.st.DB.QueryContext(ctx,
				`SELECT m.id FROM memory_refs r
				   JOIN memories m ON m.id = r.memory_id
				  WHERE r.ref_type=? AND r.ref_value IN (`+valPlaceholders+`)
				    AND m.kind IN (`+kindPlaceholders+`) AND m.status='active'
				    AND (m.branch IS NULL OR m.branch=?)`+extraWhere,
				args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				idset[id] = true
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		return nil
	}
	if err := queryRefs(RefFile, files); err != nil {
		return nil, err
	}
	if err := queryRefs(RefSymbol, symbols); err != nil {
		return nil, err
	}
	recs, err := e.loadByIDs(ctx, idset)
	if err != nil {
		return nil, err
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].UpdatedAt > recs[j].UpdatedAt })
	return recs, nil
}

// GuidanceForCode returns active do_not_repeat (guardrail), decision (rationale)
// and learning (how-it-works knowledge) memories anchored to any of the given
// files or symbols, branch-visible, most-recently-updated first. It powers the
// high-precision just-in-time guidance tier in the read/edit hooks: the moment
// the agent touches a file carrying a "don't do this", "we settled on this" or
// "here is how this works" memory, that guidance reappears — so prior decisions
// are respected, prior mistakes are not repeated, and hard-won knowledge fires
// at the point of change instead of living in an always-loaded instructions
// file. Bug and todo kinds have their own tiers; preference stays recall-only
// (preferences are rarely about one file). Anchored memories dedup once per
// session (dedupSurfaced), so including learning cannot make the tier chatty.
func (e *Engine) GuidanceForCode(ctx context.Context, branch string, files, symbols []string) ([]*Record, error) {
	return e.memoriesForCodeByKinds(ctx, branch, []Kind{KindDoNotRepeat, KindDecision, KindLearning}, files, symbols)
}
