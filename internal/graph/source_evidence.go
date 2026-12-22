package graph

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/parse/grammar"
	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

// SourceDefinition is a single version-checked definition. The source can
// begin before the declaration line, e.g. at a Python decorator.
type SourceDefinition struct {
	Text       string
	StartLine  int
	StartByte  int
	Statements []StatementSpan
	Usage      SnippetUsage
}

// StatementSpan is a complete top-level statement within Text. Byte
// offsets are relative to Text, with an exclusive end. Lines are absolute.
type StatementSpan struct {
	Start, End   int
	Line         int
	Control      bool // includes a conditional, loop, or other nested control flow
	FollowsGuard bool // a terminal result that depends on a preceding control
}

// Bound automatic reads independently of the agent's output budget.
// Large or unverified definitions remain available as locations.
const (
	MaxEvidenceBytes       = 2 << 20
	maxEvidenceDefinitions = 16
	maxEvidenceFile        = 512 << 10
	maxEvidenceBody        = 64 << 10
)

// ReadEvidence requires a fresh scope from the caller. It resolves exact
// versions in a short snapshot and reads each file at most once outside
// the transaction. Missing entries are unavailable
// for source delivery. The caller shares the remaining byte limit across repos.
func (e *Engine) ReadEvidence(ctx context.Context, worktree string, hits []SearchResult, byteLimit int) (map[string]SourceDefinition, int, error) {
	if len(hits) == 0 || byteLimit <= 0 {
		return nil, 0, ctx.Err()
	}
	hits = hits[:min(len(hits), maxEvidenceDefinitions)]
	byID, err := e.evidenceRows(ctx, worktree, hits)
	if err != nil || len(byID) == 0 {
		return nil, 0, err
	}
	var paths []string
	files := make(map[string][]SnippetCandidate)
	for _, h := range hits {
		d, ok := byID[h.NodeID]
		if !ok || d.Path != h.Path || d.QualifiedName != h.QualifiedName || d.fileHash != h.fileHash || d.Ref == "" || d.endByte-d.startByte > maxEvidenceBody {
			continue
		}
		delete(byID, h.NodeID)
		if _, found := files[d.Path]; !found {
			paths = append(paths, d.Path)
		}
		files[d.Path] = append(files[d.Path], d)
	}
	root, err := openWorktree(worktree)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	out := make(map[string]SourceDefinition)
	reader := evidenceReader{root: root, remaining: min(byteLimit, MaxEvidenceBytes)}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, reader.spent, err
		}
		if src, ok := reader.read(path, files[path][0].fileHash); ok {
			e.collectDefinitions(ctx, src, files[path], out)
		}
	}
	return out, reader.spent, ctx.Err()
}

// One buffer per request. A failed read or stale version still spends the
// bytes it attempted. The next read invalidates the returned slice.
type evidenceReader struct {
	root             worktreeFiles
	buf              bytes.Buffer
	remaining, spent int
}

func (r *evidenceReader) read(path, hash string) ([]byte, bool) {
	f, size, err := openRegular(r.root, path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if size < 0 || size > maxEvidenceFile || size > int64(r.remaining) {
		return nil, false
	}
	r.spent += int(size)
	r.remaining -= int(size)
	src, err := readSourceBytes(f, size, &r.buf)
	if err != nil || sha256hex(src) != hash {
		return nil, false
	}
	return src, true
}

// A single statement gives all candidates one snapshot and avoids a
// separate sorted name-resolution query for each already known node ID.
// Only exact path, name and full file hash matches survive the join above.
func (e *Engine) evidenceRows(ctx context.Context, worktree string, hits []SearchResult) (map[string]SnippetCandidate, error) {
	args := make([]any, 0, len(hits)+1)
	args = append(args, worktree)
	for _, h := range hits {
		args = append(args, h.NodeID)
	}
	byID := make(map[string]SnippetCandidate, len(hits))
	err := store.ReadRows(ctx, e.st.DB, `
SELECT n.id, n.kind, n.qualified_name, n.start_byte, n.end_byte, f.path, f.content_hash, f.language
  FROM nodes n CROSS JOIN files f ON f.id=n.file_id
 WHERE f.worktree=? AND n.id IN (`+placeholders(len(hits))+`)`, func(rows *sql.Rows) error {
		for rows.Next() {
			var d SnippetCandidate
			if err := rows.Scan(&d.id, &d.Kind, &d.QualifiedName, &d.startByte, &d.endByte, &d.Path, &d.fileHash, &d.language); err != nil {
				return err
			}
			d.Ref = symbolRef(d.id, d.fileHash)
			byID[d.id] = d
		}
		return nil
	}, args...)
	return byID, err
}

func (e *Engine) collectDefinitions(ctx context.Context, src []byte, defs []SnippetCandidate, out map[string]SourceDefinition) {
	var tree *sitter.Tree
	triedFile := false
	for _, d := range defs {
		if ctx.Err() != nil {
			break
		}
		if d.startByte < 0 || d.endByte > len(src) || d.startByte >= d.endByte {
			continue
		}
		text := string(src[d.startByte:d.endByte])
		if !utf8.ValidString(text) || secretfilter.CheckText("source", text) != nil {
			continue
		}
		body := SourceDefinition{
			Text: text, StartByte: d.startByte, StartLine: bytes.Count(src[:d.startByte], []byte("\n")) + 1,
			Usage: SnippetUsage{ledger: e.led, path: d.Path, file: ledger.EstimateTokensBytes(len(src)), body: ledger.EstimateTokens(text)},
		}
		// Parse just the verified declaration when possible. A method
		// that needs an enclosing type can share one file-level fallback.
		if !IsTypeKind(d.Kind) {
			if tree == nil {
				body.Statements = fragmentSpans(src, d, body.StartLine)
				if body.Statements == nil && !triedFile && ctx.Err() == nil {
					triedFile = true
					tree = grammar.ParseFragment(d.language, src)
				}
			}
			if tree != nil {
				body.Statements = statementSpans(tree.RootNode(), d, 1)
			}
		}
		out[d.Ref] = body
	}
	if tree != nil {
		tree.Close()
	}
}

// Preserve indentation before decorators. Work in fragment-relative
// bytes, but emit statement positions in absolute file lines.
func fragmentSpans(src []byte, d SnippetCandidate, firstLine int) []StatementSpan {
	start := d.startByte
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t') {
		start--
	}
	tree := grammar.ParseFragment(d.language, src[start:d.endByte])
	if tree == nil {
		return nil
	}
	defer tree.Close()
	d.startByte -= start
	d.endByte -= start
	return statementSpans(tree.RootNode(), d, firstLine)
}

// Use only declarations with a recognizable statement list. In particular
// never descend through a control-flow node and lose the condition for a
// return or throw. Unknown grammars fall back to the full definition.
func statementSpans(root *sitter.Node, d SnippetCandidate, firstLine int) []StatementSpan {
	n := root.NamedDescendantForByteRange(uint(d.startByte), uint(d.endByte))
	if n == nil || n.HasError() {
		return nil
	}
	if inner := n.ChildByFieldName("definition"); inner != nil {
		n = inner
	}
	body := n.ChildByFieldName("body")
	if body == nil || body.StartByte() < uint(d.startByte) || body.EndByte() > uint(d.endByte) {
		return nil
	}
	switch body.Kind() {
	case "block", "statement_block", "compound_statement", "function_body":
	default:
		return nil
	}
	// Go groups the statements in a list. Comments can be siblings
	// of that list, so its position in the block isn't fixed.
	for i := uint(0); i < min(body.NamedChildCount(), 256); i++ {
		if list := body.NamedChild(i); list.Kind() == "statement_list" {
			body = list
			break
		}
	}
	if body.NamedChildCount() > 256 {
		return nil
	}
	var spans []StatementSpan
	for i := uint(0); i < body.NamedChildCount(); i++ {
		child := body.NamedChild(i)
		if child.IsExtra() || strings.Contains(child.Kind(), "comment") {
			continue
		}
		stmt := child
		if child.Kind() == "expression_statement" && child.NamedChildCount() == 1 {
			stmt = child.NamedChild(0)
			if stmt.Kind() == "string" || stmt.Kind() == "concatenated_string" {
				// A Python docstring alone cannot demonstrate behavior.
				continue
			}
		}
		control := stmt.ChildByFieldName("condition") != nil || stmt.ChildByFieldName("body") != nil
		terminal := d.language == "rust" && i+1 == body.NamedChildCount() && !control
		switch stmt.Kind() {
		case "return_statement", "return_expression", "raise_statement", "throw_statement", "throw_expression":
			terminal = true
		}
		spans = append(spans, StatementSpan{Start: int(child.StartByte()) - d.startByte,
			End: int(child.EndByte()) - d.startByte, Line: int(child.StartPosition().Row) + firstLine,
			Control: control, FollowsGuard: terminal && len(spans) > 0 && spans[len(spans)-1].Control})
	}
	return spans
}
