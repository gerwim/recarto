package graph

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// Only a run of capitals followed by a lowercase s can change the
// tokenizer's output on upgrade from v45. Check the original bytes,
// including comments, before rewriting both text indexes.
var possiblePlural = regexp.MustCompile(`\p{Lu}{2}s`)

func changedTokenization(src []byte, path string) bool {
	return possiblePlural.Match(src) || possiblePlural.MatchString(path)
}

func locationTerms(path string) string {
	return strings.Join(searchWords(strings.TrimSuffix(path, filepath.Ext(path)), 24), " ")
}

func (s *writeStmts) writeDocument(ctx context.Context, rowID int64, n *nodeRow, location string, refreshName bool) error {
	if refreshName {
		if _, err := s.fts.ExecContext(ctx, rowID, n.id, n.ftsName, n.ftsQN); err != nil {
			return err
		}
	}
	_, err := s.ftsStem.ExecContext(ctx, rowID, n.id, n.ftsName, n.ftsQN, n.declaration, location, n.documentation)
	return err
}

var errChangedDeclarations = errors.New("indexed declarations changed during search refresh")

// Update body forms and affected documents without changing identities,
// edges or the journal. Clear the flag in the same transaction so a
// retry is safe.
func (s *writeStmts) refreshFile(ctx context.Context, c store.Conn, worktree string, pf parsedFile) error {
	if pf.write == refreshSearch {
		if err := s.refreshDocuments(ctx, c, worktree, pf); err != nil {
			return err
		}
	}
	id, err := s.writeSource(ctx, pf.graph.source)
	if err != nil {
		return err
	}
	res, err := c.ExecContext(ctx, `UPDATE files SET mtime=?,size=?,refresh_terms=0,reparse=0,source_rowid=?
        WHERE worktree=? AND path=? AND content_hash=?`, pf.mtime, pf.size, id, worktree, pf.path, pf.hash)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("source changed during search refresh")
	}
	return err
}

func (s *writeStmts) refreshDocuments(ctx context.Context, c store.Conn, worktree string, pf parsedFile) error {
	var fileID string
	var count int
	if err := c.QueryRowContext(ctx, `SELECT f.id, (SELECT count(*) FROM nodes n WHERE n.file_id=f.id)
		FROM files f WHERE worktree=? AND path=? AND content_hash=?`,
		worktree, pf.path, pf.hash).Scan(&fileID, &count); err != nil {
		return err
	}
	kept, err := reuseNodeIDs(ctx, c, fileID, pf.graph)
	if err != nil {
		return err
	}
	if len(kept) != count || count != len(pf.graph.nodes) {
		return errChangedDeclarations
	}
	location := locationTerms(pf.path)
	for i := range pf.graph.nodes {
		n := &pf.graph.nodes[i]
		if n.form != 0 {
			if _, err := s.formUpd.ExecContext(ctx, n.form, n.id); err != nil {
				return err
			}
		}
		if pf.refreshWords {
			if err := s.writeDocument(ctx, kept[n.id], n, location, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// A grammar upgrade can require parsing many files and changing few.
// Compare only against known prior rules. Future or unknown reasons
// always replace the graph, as do edits made since the last parse.
type parserRefresh int

const webAndSchemaRefresh parserRefresh = 1 // migration 48

func (reason parserRefresh) affects(result parse.Result, content []byte) bool {
	if reason != webAndSchemaRefresh {
		return true
	}
	switch result.Language {
	case "javascript", "typescript", "tsx", "vue", "svelte":
		// v48 changed only Flow declarations and wrapped bindings for
		// these languages. Use the actual parse to find the latter.
		return bytes.Contains(content, []byte("@flow")) || slices.ContainsFunc(result.Symbols, func(s parse.Symbol) bool {
			return s.Kind == "binding"
		})
	default:
		return true
	}
}
