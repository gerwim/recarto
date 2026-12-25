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
	"github.com/gerwim/recarto/internal/parse/grammar"
	"github.com/gerwim/recarto/internal/store"
)

type termRefresh int

// An older pending refresh (1) also updates the body form. It must
// run even if a file has no numbered identifiers.
const numberedTerms termRefresh = 2

func (r termRefresh) required(path string, content []byte) bool {
	switch r {
	case 0:
		return false
	case numberedTerms:
		return possibleNumber(content) || possibleNumber([]byte(path))
	default:
		return true
	}
}

// A changed word must contain a digit next to a letter. Treat a UTF-8
// neighbor as a possible letter without decoding the entire file.
func possibleNumber(src []byte) bool {
	letter := func(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c >= 0x80 }
	for i, b := range src {
		if '0' <= b && b <= '9' && (i > 0 && letter(src[i-1]) || i+1 < len(src) && letter(src[i+1])) {
			return true
		}
	}
	return false
}

// A refresh queued before v52 also covers the plural acronym change
// from v46. Check both the file and its path before replacing the indexes.
var possiblePlural = regexp.MustCompile(`\p{Lu}{2}s`)

func changedTokenization(src []byte, path string) bool {
	return numberedTerms.required(path, src) || possiblePlural.Match(src) || possiblePlural.MatchString(path)
}

// Only the changed declarations need to be written into FTS. An
// identifier in one method body rarely changes any declaration.
type documentRefresh struct {
	forms bool
	rows  []int
}

func (r termRefresh) documents(path string, src []byte, res parse.Result, nodes []nodeRow) documentRefresh {
	plan := documentRefresh{forms: r != numberedTerms}
	if plan.forms && !changedTokenization(src, path) {
		return plan
	}
	all := plan.forms || possibleNumber([]byte(path))
	for i := range nodes {
		n := &nodes[i]
		if all || possibleNumber([]byte(n.qn)) || possibleNumber([]byte(n.signature)) ||
			possibleNumber(symbolDocumentation(src, &res.Symbols[i], res.Language)) {
			plan.rows = append(plan.rows, i)
		}
	}
	return plan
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

// Backfill derived data without changing node or edge identities or the
// journal. Clear the flags in the same transaction so a retry is safe.
func (s *writeStmts) refreshFile(ctx context.Context, c store.Conn, worktree string, pf parsedFile) error {
	if pf.write&refreshDerived != 0 {
		if err := s.refreshDeclarations(ctx, c, worktree, pf); err != nil {
			return err
		}
	}
	// Updating source_rowid would also invalidate semantic documents.
	q := `UPDATE files SET mtime=?,size=?,inode=?,ctime_ns=?,refresh_terms=0,reparse=0`
	args := []any{pf.mtime, pf.size, pf.stat.inode, pf.stat.ctime}
	if pf.write&refreshGoMethods != 0 {
		q += ",go_package=?"
		args = append(args, pf.graph.module.goPackage)
	}
	if pf.write&refreshSource != 0 {
		id, err := s.writeSource(ctx, pf.graph.source)
		if err != nil {
			return err
		}
		q += ",source_rowid=?"
		args = append(args, id)
	}
	res, err := c.ExecContext(ctx, q+` WHERE worktree=? AND path=? AND content_hash=?`, append(args, worktree, pf.path, pf.hash)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("source changed during search refresh")
	}
	return err
}

func (s *writeStmts) refreshDeclarations(ctx context.Context, c store.Conn, worktree string, pf parsedFile) error {
	var fileID string
	var count int
	if err := c.QueryRowContext(ctx, `SELECT f.id, (SELECT count(*) FROM nodes n WHERE n.file_id=f.id)
		FROM files f WHERE worktree=? AND path=? AND content_hash=?`,
		worktree, pf.path, pf.hash).Scan(&fileID, &count); err != nil {
		return err
	}
	if pf.write&(refreshSearch|refreshReceivers|refreshGoMethods) != 0 || (pf.write&refreshModules != 0 && len(pf.graph.module.exports) > 0) {
		kept, err := reuseNodeIDs(ctx, c, fileID, pf.graph)
		if err != nil {
			return err
		}
		if len(kept) != count || count != len(pf.graph.nodes) {
			return errChangedDeclarations
		}
		if pf.write&refreshReceivers != 0 {
			for i := range pf.graph.nodes {
				n := &pf.graph.nodes[i]
				if n.kind == "impl" {
					if _, err := c.ExecContext(ctx, `UPDATE nodes SET dispatch=? WHERE id=? AND kind='impl'`, n.dispatch, n.id); err != nil {
						return err
					}
				}
			}
		}
		if pf.write&refreshSearch != 0 {
			if err := s.refreshDocuments(ctx, pf, kept); err != nil {
				return err
			}
		}
	}
	if pf.write&refreshModules != 0 {
		if err := s.refreshModule(ctx, c, fileID, pf.graph); err != nil {
			return err
		}
	}
	if pf.write&refreshWebBases != 0 {
		return s.refreshWebBases(ctx, c, fileID, pf)
	}
	if pf.write&refreshGoMethods != 0 {
		return s.refreshGo(ctx, c, fileID, pf.graph)
	}
	return nil
}

func (s *writeStmts) refreshDocuments(ctx context.Context, pf parsedFile, kept map[string]int64) error {
	if pf.refresh.forms {
		for i := range pf.graph.nodes {
			n := &pf.graph.nodes[i]
			if n.form != 0 {
				if _, err := s.formUpd.ExecContext(ctx, n.form, n.id); err != nil {
					return err
				}
			}
		}
	}
	location := locationTerms(pf.path)
	for _, i := range pf.refresh.rows {
		n := &pf.graph.nodes[i]
		if err := s.writeDocument(ctx, kept[n.id], n, location, pf.refresh.forms || possibleNumber([]byte(n.qn))); err != nil {
			return err
		}
	}
	return nil
}

// A grammar upgrade can require parsing many files and changing few.
// Compare only against known prior rules. Future or unknown reasons
// always replace the graph, as do edits made since the last parse.
type parserRefresh int

const (
	declarationsRefresh parserRefresh = 1  // migrations 48, 66, 67, 69–74 and 76
	loopMacroRefresh    parserRefresh = 2  // migration 51
	moduleRefresh       parserRefresh = 3  // migrations 54–56 and 65
	goValueRefresh      parserRefresh = 4  // migration 57
	receiverRefresh     parserRefresh = 5  // migration 58
	headerRefresh       parserRefresh = 6  // migrations 59 and 68
	reexportRefresh     parserRefresh = 7  // migration 60
	goMethodRefresh     parserRefresh = 8  // migration 61
	webBaseRefresh      parserRefresh = 9  // migration 62
	pythonOrderRefresh  parserRefresh = 10 // migration 64
)

// An unchanged file can clear the migration flag without extraction,
// rebuilding its graph or reporting edits if the old parse is unaffected.
func (reason parserRefresh) needsParse(path string, content []byte) bool {
	switch reason {
	case 0, pythonOrderRefresh:
		return false
	case goValueRefresh:
		return grammar.NeedsGoValueRefresh(content)
	case reexportRefresh:
		return parse.MayReexport(content) || parse.MayHaveWebBases(content)
	case webBaseRefresh:
		return parse.MayHaveWebBases(content)
	case headerRefresh:
		return grammar.MayHaveTemplate(content)
	case loopMacroRefresh:
		// Upgrading through v51, v59 and v68 can require both.
		lang, _ := parse.LangForExt(path)
		if (lang == "cpp" || strings.HasSuffix(path, ".h")) && grammar.MayHaveTemplate(content) {
			return true
		}
		return grammar.NeedsLoopRefresh(lang, content)
	default:
		return true
	}
}

func (reason parserRefresh) affects(result parse.Result, content []byte) bool {
	if reason == headerRefresh {
		return result.Language != "c"
	}
	if reason == receiverRefresh {
		return result.Language != "rust"
	}
	if reason == reexportRefresh || reason == webBaseRefresh {
		return false // only binding metadata can change
	}
	if reason == goMethodRefresh {
		return result.Language != "go"
	}
	if reason == moduleRefresh {
		// Upgrading from before v56 can request both binding metadata
		// and syntax recovery for a Go file. Only the latter needs new nodes.
		return result.Language == "go" && grammar.NeedsGoValueRefresh(content)
	}
	if reason != declarationsRefresh {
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
