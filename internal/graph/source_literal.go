package graph

import (
	"bytes"
	"context"
	"database/sql"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
)

const (
	maxLiteralFiles = 512
	maxLiteralBytes = 8 << 20
	maxLiteralLines = 5
)

// LiteralEvidence is the bounded, indexed counterpart of SearchContent.
// Narrow exact phrases before opening any files. A broad candidate set
// goes straight to the specialist instead of favouring early paths.
// The boolean reports any omissions within the indexed scope.
func (e *Engine) LiteralEvidence(ctx context.Context, worktree, literal string, files []string) ([]ContentMatch, bool, error) {
	if literal == "" || len(literal) > maxLineLen || strings.ContainsAny(literal, "\r\n") || len(files) > maxTaskClues {
		return nil, true, ctx.Err()
	}
	paths, hashes, partial, err := e.literalFiles(ctx, worktree, literal, files)
	if err != nil || len(paths) > maxLiteralFiles {
		return nil, true, err
	}
	if len(paths) == 0 {
		return nil, partial, ctx.Err()
	}
	listed, err := liveGitPaths(ctx, worktree, paths...)
	if err != nil {
		return nil, true, err
	}
	root, err := openWorktree(worktree)
	if err != nil {
		return nil, true, err
	}
	defer root.Close()
	reader := evidenceReader{root: root, remaining: maxLiteralBytes}
	re, err := compilePattern(literal, false, false)
	if err != nil {
		return nil, true, err
	}
	matcher := newLineMatcher(re)
	var hits []contentHit
	for _, path := range orderedTextFiles(paths) {
		if err := ctx.Err(); err != nil {
			return nil, true, err
		}
		if listed != nil && !listed[path] {
			partial = true
			continue
		}
		content, ok := reader.read(path, hashes[path])
		if !ok {
			partial = true
			continue
		}
		if !matcher.possible(content) || looksBinary(content) {
			continue
		}
		scan := scanLines(ctx, matcher, path, content, maxLiteralLines-len(hits), true)
		partial = partial || scan.total > len(scan.hits)
		for _, hit := range scan.hits {
			if !verifiedLine(content, hit, literal) {
				partial = true
				continue
			}
			hit.hash = hashes[path]
			hits = append(hits, hit)
		}
	}
	if err := e.attributeContent(ctx, worktree, hits); err != nil {
		return nil, true, err
	}
	var out []ContentMatch
	for _, hit := range hits {
		out = append(out, hit.ContentMatch)
	}
	return out, partial, ctx.Err()
}

// Validate the full logical line, including anything the content
// search renderer would normally trim away.
func verifiedLine(content []byte, hit contentHit, literal string) bool {
	start := bytes.LastIndexByte(content[:hit.offset], '\n') + 1
	line, _, _ := bytes.Cut(content[start:], []byte{'\n'})
	return len(line) <= maxLineLen && utf8.Valid(line) &&
		secretfilter.CheckText("source", string(line)) == nil && strings.Contains(hit.Text, literal)
}

func literalFilter(literal string) string {
	var tags []string
	phraseFingerprints([]byte(literal), func(h uint32) {
		if len(tags) < 12 {
			tags = append(tags, strconv.FormatUint(uint64(h), 36))
		}
	})
	if len(tags) == 0 {
		return ""
	}
	return strings.Join(tags, " AND ")
}

func (e *Engine) literalFiles(ctx context.Context, worktree, literal string, files []string) ([]string, map[string]string, bool, error) {
	var partial bool
	query := "SELECT path, content_hash FROM files WHERE worktree=?"
	args := []any{worktree}
	if len(files) > 0 {
		query += " AND path IN (" + placeholders(len(files)) + ")"
		for _, file := range files {
			args = append(args, file)
		}
	} else if match := literalFilter(literal); match != "" {
		// Oversize and binary files cannot supply a verified line. Report
		// omissions without enumerating their paths or opening them.
		err := e.st.DB.QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM source_fts t CROSS JOIN files f ON f.source_rowid=t.rowid
             WHERE f.worktree=? AND source_fts MATCH ?)`, worktree, unfilteredSource).Scan(&partial)
		if err != nil {
			return nil, nil, true, err
		}
		// Keep unmapped files eligible during an interrupted backfill. Drive
		// the search from the postings even when the worktree is very large.
		query = `SELECT f.path, f.content_hash
            FROM source_fts t CROSS JOIN files f ON f.source_rowid=t.rowid
            WHERE f.worktree=? AND source_fts MATCH ?
            UNION ALL
            SELECT path, content_hash FROM files WHERE worktree=? AND source_rowid IS NULL`
		args = append(args, match, worktree)
	}
	query += " ORDER BY path LIMIT ?"
	args = append(args, maxLiteralFiles+1)
	var paths []string
	hashes := make(map[string]string)
	err := store.ReadRows(ctx, e.st.DB, query, func(rows *sql.Rows) error {
		for rows.Next() {
			var path, hash string
			if err := rows.Scan(&path, &hash); err != nil {
				return err
			}
			paths = append(paths, path)
			hashes[path] = hash
		}
		return nil
	}, args...)
	return paths, hashes, partial, err
}
