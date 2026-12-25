package graph

import (
	"bytes"
	"context"
	"unicode"
	"unicode/utf8"
)

// An identifier can appear several times on one line. Suppress only the
// occurrences accounted for by declarations or by a different known target.
// Retain additional mentions in comments, dynamic calls and string literals.
type excludedLines struct {
	hash  string
	lines map[int]int
}

func (e *Engine) referenceExclusions(ctx context.Context, worktree, symbol, leaf string) (map[string]*excludedLines, error) {
	// Rust impl blocks are themselves uses of the named type.
	query := `
SELECT f.path, f.content_hash, n.start_line, count(DISTINCT n.start_byte)
  FROM nodes n JOIN files f ON f.id = n.file_id
 WHERE n.name = ? AND n.kind <> 'impl' AND f.worktree = ?
 GROUP BY f.id, n.start_line`
	args := []any{leaf, worktree}
	if symbol != leaf {
		cond, target := literalSymbol(symbol)
		query += `
UNION ALL
SELECT f.path, f.content_hash, e.line, count(DISTINCT e.start_byte)
  FROM edges e JOIN files f ON f.id = e.file_id JOIN nodes n ON n.id = e.dst_node_id
 WHERE e.dst_name = ? AND f.worktree = ? AND NOT ` + cond + `
 GROUP BY f.id, e.line`
		args = append(args, leaf, worktree)
		args = append(args, target...)
	}
	rows, err := e.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]*excludedLines)
	for rows.Next() {
		var path, hash string
		var line, count int
		if err := rows.Scan(&path, &hash, &line, &count); err != nil {
			return nil, err
		}
		if out[path] == nil {
			out[path] = &excludedLines{hash: hash, lines: make(map[int]int)}
		}
		out[path].lines[line] += count
	}
	return out, rows.Err()
}

// Match a complete identifier without consuming its delimiters. Go's
// regexp word boundary is ASCII-only, and consuming a delimiter would skip
// the second hit in "name.name". Offset the excerpt at the name itself.
func wordIndex(line, word []byte, skip int) (int, int, bool) {
	return wordRange(line, word, 0, len(line), &skip)
}

// wordRange accepts starts in [lo, hi). Look behind and ahead in the
// surrounding bytes for Unicode word boundaries, even across chunks.
func wordRange(line, word []byte, lo, hi int, skip *int) (int, int, bool) {
	if len(word) == 0 {
		return 0, 0, false
	}
	for pos := lo; pos < hi && pos <= len(line)-len(word); {
		i := bytes.Index(line[pos:], word)
		if i < 0 {
			break
		}
		start := pos + i
		if start >= hi {
			break
		}
		end := start + len(word)
		before, _ := utf8.DecodeLastRune(line[:start])
		after, _ := utf8.DecodeRune(line[end:])
		if !wordRune(before) && !wordRune(after) {
			if *skip == 0 {
				return start, end, true
			}
			*skip--
			pos = end
		} else {
			pos = start + 1
		}
	}
	return 0, 0, false
}

func wordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r)
}
