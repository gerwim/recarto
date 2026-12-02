package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
)

// graphRefResolver answers memory.RefResolver from the code graph (files/nodes)
// in the shared store, scoped to a worktree. When the worktree has no graph rows
// it reports nothing as dangling or drifted, so recall degrades gracefully.
type graphRefResolver struct{ st *store.Store }

func (g graphRefResolver) Dangling(ctx context.Context, worktree string, refs []memory.Ref) ([]memory.Ref, error) {
	resolved, indexed, err := g.ResolveRefs(ctx, worktree, refs)
	if err != nil || !indexed {
		return nil, err
	}
	var dangling []memory.Ref
	for _, rr := range resolved {
		if !rr.Present {
			dangling = append(dangling, rr.Ref)
		}
	}
	return dangling, nil
}

func (g graphRefResolver) ResolveRefs(ctx context.Context, worktree string, refs []memory.Ref) ([]memory.ResolvedRef, bool, error) {
	var exists int
	err := g.st.DB.QueryRowContext(ctx,
		`SELECT 1 FROM files WHERE worktree=? LIMIT 1`, worktree).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	anchoredFiles := make(map[string]bool)
	for _, r := range refs {
		if r.Type == memory.RefFile {
			anchoredFiles[r.Value] = true
		}
	}

	out := make([]memory.ResolvedRef, 0, len(refs))
	for _, r := range refs {
		switch r.Type {
		case memory.RefFile:
			var anchorHash string
			err := g.st.DB.QueryRowContext(ctx,
				`SELECT anchor_hash FROM files WHERE worktree=? AND path=? LIMIT 1`,
				worktree, r.Value).Scan(&anchorHash)
			if errors.Is(err, sql.ErrNoRows) {
				out = append(out, memory.ResolvedRef{Ref: r, Present: false})
				continue
			}
			if err != nil {
				return nil, true, err
			}
			out = append(out, memory.ResolvedRef{Ref: r, Present: true, Hash: anchorHash})

		case memory.RefSymbol:
			rr, err := g.resolveSymbolRef(ctx, worktree, r, anchoredFiles)
			if err != nil {
				return nil, true, err
			}
			out = append(out, rr)
		}
	}
	return out, true, nil
}

func (g graphRefResolver) resolveSymbolRef(ctx context.Context, worktree string, r memory.Ref, anchoredFiles map[string]bool) (memory.ResolvedRef, error) {
	rows, err := g.st.DB.QueryContext(ctx,
		`SELECT f.path, n.body_hash
		   FROM nodes n JOIN files f ON n.file_id = f.id
		  WHERE f.worktree = ? AND (n.name = ? OR n.qualified_name = ?)`,
		worktree, r.Value, r.Value)
	if err != nil {
		return memory.ResolvedRef{}, err
	}
	defer rows.Close()

	type match struct {
		path     string
		bodyHash string
	}
	var matches []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.path, &m.bodyHash); err != nil {
			return memory.ResolvedRef{}, err
		}
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		return memory.ResolvedRef{}, err
	}
	if len(matches) == 0 {
		return memory.ResolvedRef{Ref: r, Present: false}, nil
	}

	if len(anchoredFiles) > 0 {
		var narrowed []match
		for _, m := range matches {
			if anchoredFiles[m.path] {
				narrowed = append(narrowed, m)
			}
		}
		if len(narrowed) > 0 {
			matches = narrowed
		}
	}

	fileSet := make(map[string]bool, len(matches))
	var files, hashes []string
	for _, m := range matches {
		if !fileSet[m.path] {
			fileSet[m.path] = true
			files = append(files, m.path)
		}
		if m.bodyHash != "" {
			hashes = append(hashes, m.bodyHash)
		}
	}
	sort.Strings(files)

	var combined string
	switch len(hashes) {
	case 0:
		combined = ""
	case 1:
		combined = hashes[0]
	default:
		sort.Strings(hashes)
		sum := sha256.Sum256([]byte(strings.Join(hashes, "\x00")))
		combined = hex.EncodeToString(sum[:8])
	}
	return memory.ResolvedRef{Ref: r, Present: true, Hash: combined, Files: files}, nil
}
