package graph

import (
	"bytes"
	"context"
	"database/sql"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/parse/grammar"
	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

// SourceDefinition is a single version-checked definition. The source can
// begin before the declaration line, e.g. at a Python decorator.
type SourceDefinition struct {
	Text          string
	StartLine     int
	StartByte     int
	Statements    []StatementSpan
	Documentation string // contiguous leading comment, including whitespace up to Text
	usage         SnippetUsage
}

// Usage charges the full text that reached the agent, including optional
// leading documentation. Partial statements earn no snippet credit.
func (d SourceDefinition) Usage(text string) SnippetUsage {
	u := d.usage
	u.body = ledger.EstimateTokens(text)
	return u
}

// StatementSpan is a complete statement within Text. Byte offsets are
// relative to Text, with an exclusive end. Lines are absolute.
type StatementSpan struct {
	Start, End   int
	Line         int
	FinallyStart int              // optional offset of a complete final cleanup clause
	Control      bool             // includes a conditional, loop, or other nested control flow
	Input        string           // adjacent assignment and use of the same name
	FollowsGuard bool             // a terminal result that depends on a preceding control
	Blocks       []StatementGroup // nested blocks inside a large outer control statement
}

// StatementGroup holds contiguous inner statements or self-headed branch
// arms extracted from a large control statement.
type StatementGroup struct {
	Spans       []StatementSpan
	Conditional bool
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
// the transaction. Missing entries are unavailable for source delivery.
// The caller shares the remaining byte limit across repos.
func (e *Engine) ReadEvidence(ctx context.Context, worktree string, hits []SearchResult, byteLimit int) (map[string]SourceDefinition, int, error) {
	return e.readEvidence(ctx, worktree, hits, byteLimit, withStatements)
}

// Text-only consumers need the same identity, revision and source checks
// as excerpts. Avoid parsing bodies and collecting adjacent documentation
// they cannot use.
type definitionDetail uint8

const (
	verifiedText definitionDetail = iota
	withStatements
)

func (e *Engine) readEvidence(ctx context.Context, worktree string, hits []SearchResult, byteLimit int, detail definitionDetail) (map[string]SourceDefinition, int, error) {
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
			e.collectDefinitions(ctx, src, files[path], detail, out)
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
	src, ok := r.live(path, maxEvidenceFile)
	if !ok || sha256hex(src) != hash {
		return nil, false
	}
	return src, true
}

// live reads only regular files in this checkout. Consumers of indexed
// metadata must use read above to verify the matching version.
func (r *evidenceReader) live(path string, limit int) ([]byte, bool) {
	f, size, err := openRegular(r.root, path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if size < 0 || size > int64(limit) || size > int64(r.remaining) {
		return nil, false
	}
	r.spent += int(size)
	r.remaining -= int(size)
	src, err := readSourceBytes(f, size, &r.buf)
	if err != nil {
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

// Include a whole adjacent comment or none of it. Keep the line endings
// and indentation between the comment and the first declaration byte.
func adjacentDocumentation(before []byte, language string) string {
	doc := bytes.TrimLeft(precedingComment(before, language), "\r\n")
	if len(doc) == 0 || len(doc) > maxDocBytes {
		return ""
	}
	tail := before[max(0, len(before)-maxDocBytes):]
	i := bytes.LastIndex(tail, doc)
	if i < 0 || !utf8.Valid(tail[i:]) {
		return ""
	}
	text := string(tail[i:])
	if secretfilter.CheckText("documentation", text) != nil {
		return ""
	}
	return text
}

func (e *Engine) collectDefinitions(ctx context.Context, src []byte, defs []SnippetCandidate, detail definitionDetail, out map[string]SourceDefinition) {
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
			usage: SnippetUsage{ledger: e.led, path: d.Path, file: ledger.EstimateTokensBytes(len(src))},
		}
		if detail == verifiedText {
			out[d.Ref] = body
			continue
		}
		body.Documentation = adjacentDocumentation(src[:d.startByte], d.language)
		if !IsTypeKind(d.Kind) {
			// Parse just the declaration when possible. A method that
			// needs its enclosing type can share one file-level fallback.
			if tree == nil {
				body.Statements = fragmentSpans(src, d, body.StartLine)
				if body.Statements == nil && !triedFile && ctx.Err() == nil {
					triedFile = true
					tree = grammar.ParseSourceRange(d.language, src, src)
				}
			}
			if tree != nil {
				body.Statements = statementSpans(tree.RootNode(), src, d, 1)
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
	fragment, prefix := grammar.DeclarationSource(d.language, d.Kind, src[start:d.endByte])
	tree := grammar.ParseSourceRange(d.language, src, fragment)
	if tree == nil {
		return nil
	}
	defer tree.Close()
	d.startByte += prefix - start
	d.endByte += prefix - start
	return statementSpans(tree.RootNode(), fragment, d, firstLine)
}

const maxNestedStatementDepth = 4

// Use only declarations with a recognizable statement list. When a top-level
// control statement is too large to fit compact budgets on its own, retain
// inner blocks while marking conditional children so bare exits are never
// offered without a governing condition.
func statementSpans(root *sitter.Node, src []byte, d SnippetCandidate, firstLine int) []StatementSpan {
	body := parse.StatementList(parse.CallableBodyAt(root, uint(d.startByte), uint(d.endByte)))
	if body == nil || body.StartByte() < uint(d.startByte) || body.EndByte() > uint(d.endByte) {
		return nil
	}
	return statementListSpans(body, src, d, firstLine, 0)
}

func statementListSpans(body *sitter.Node, src []byte, d SnippetCandidate, firstLine, depth int) []StatementSpan {
	if body == nil || body.NamedChildCount() > 256 {
		return nil
	}
	var spans []StatementSpan
	var previous *sitter.Node
	hadControl := false
	for i := uint(0); i < body.NamedChildCount(); i++ {
		child := body.NamedChild(i)
		stmt := parse.StatementNode(child)
		if stmt == nil {
			continue
		}
		if int(child.StartByte()) < d.startByte || int(child.EndByte()) > d.endByte {
			continue
		}
		control, terminal := parse.StatementFlow(stmt)
		input := ""
		if control || terminal {
			input = parse.StatementInput(previous, stmt, src)
		}
		var finally int
		if depth == 0 {
			if clause := parse.FinallyClause(stmt); clause != nil && clause.EndByte() == child.EndByte() {
				finally = int(clause.StartByte()) - d.startByte
			}
		}
		previous = stmt
		followsGuard := terminal && (len(spans) > 0 && spans[len(spans)-1].Control || depth > 0 && hadControl)
		startAbs, endAbs := trimSpanEnd(src, int(child.StartByte()), int(child.EndByte()))
		span := StatementSpan{
			Input: input, FinallyStart: finally,
			Start: startAbs - d.startByte, End: endAbs - d.startByte,
			Line: int(child.StartPosition().Row) + firstLine, Control: control, FollowsGuard: followsGuard,
		}
		if depth < maxNestedStatementDepth {
			span.Blocks = nestedStatementGroups(stmt, src, d, firstLine, depth+1)
		}
		hadControl = hadControl || control
		spans = append(spans, span)
	}
	// The final expression can be an implicit result. Keep it with
	// a preceding guard even if the body ends with a comment.
	if last := len(spans) - 1; last > 0 && !spans[last].Control && spans[last-1].Control {
		spans[last].FollowsGuard = true
	}
	return spans
}

func trimSpanEnd(src []byte, start, end int) (int, int) {
	if start < 0 || end > len(src) || start >= end {
		return start, end
	}
	for {
		i := end
		for i > start && (src[i-1] == ' ' || src[i-1] == '\t') {
			i--
		}
		if i > start && (src[i-1] == '\n' || src[i-1] == '\r') {
			end = i - 1
			for end > start && (src[end-1] == '\n' || src[end-1] == '\r') {
				end--
			}
			continue
		}
		return start, end
	}
}

func nestedStatementGroups(stmt *sitter.Node, src []byte, d SnippetCandidate, firstLine, depth int) []StatementGroup {
	blocks := parse.NestedBlocks(stmt)
	if len(blocks) == 0 {
		return nil
	}
	var groups []StatementGroup
	for _, b := range blocks {
		if b.List != nil {
			if spans := statementListSpans(b.List, src, d, firstLine, depth); len(spans) > 0 {
				groups = append(groups, StatementGroup{Spans: spans, Conditional: b.Conditional})
			}
			continue
		}
		var arms []StatementSpan
		for _, arm := range b.Arms {
			startAbs, endAbs := trimSpanEnd(src, int(arm.StartByte), int(arm.EndByte))
			start, end := startAbs-d.startByte, endAbs-d.startByte
			if start < 0 || end > d.endByte-d.startByte || start >= end {
				continue
			}
			span := StatementSpan{Start: start, End: end, Line: int(arm.StartRow) + firstLine, Control: true}
			if depth < maxNestedStatementDepth && arm.Node != nil {
				span.Blocks = nestedStatementGroups(arm.Node, src, d, firstLine, depth+1)
			}
			arms = append(arms, span)
		}
		if len(arms) > 0 {
			groups = append(groups, StatementGroup{Spans: arms, Conditional: b.Conditional})
		}
	}
	return groups
}
