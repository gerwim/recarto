package mcp

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/ledger"
)

const defaultSnippetBudget = 2000

// fitSnippet keeps a batch in request order and leaves out whole entries
// from the end. Fetching one symbol allows lossless paging through large
// bodies, including generated one-liners and overload sets.
func (out *GetCodeSnippetOutput) fitSnippet(in GetCodeSnippetInput, budget int) error {
	if in.Cursor != "" && !out.Found {
		return fmt.Errorf("snippet changed or missing, search again")
	}
	if len(out.Candidates) > 0 {
		return fitRows(out, &out.PageInfo, &out.Candidates, nil, budget)
	}
	if len(in.Symbols) > 0 {
		before := len(out.Snippets)
		// JSON cannot shorten source text. Exclude an oversized suffix
		// before serializing any bodies, preserving the original order.
		left := ledger.ByteLimit(budget)
		for i, item := range out.Snippets {
			if len(item.Snippet) > left {
				out.Snippets = out.Snippets[:i]
				out.Skipped = in.Symbols[i:]
				break
			}
			left -= len(item.Snippet)
		}
		out.Truncated = len(out.Skipped) > 0
		for measureBudget(out, &out.BudgetUsed) > budget {
			n := len(out.Snippets)
			if n == 0 {
				return fmt.Errorf("request fewer symbols or raise token_budget")
			}
			out.Truncated = true
			out.Snippets = out.Snippets[:n-1]
			out.Skipped = in.Symbols[n-1:]
		}
		if in.TokenBudget == 0 && before == len(out.Snippets) {
			out.BudgetUsed = 0
		}
		return nil
	}
	return out.fitBody(in.Cursor, budget, in.TokenBudget != 0)
}

// A cursor binds an offset to the exact response body and definition. It
// cannot accidentally stitch two versions of an edited function together.
func (out *GetCodeSnippetOutput) bodyVersion() string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00", out.Repo, out.Path, out.QualifiedName, out.StartLine)
	// A continuation may refer to a megabyte-long generated function.
	// Keep the cursor format stable and bound the string-to-byte copy.
	buf := make([]byte, min(len(out.Snippet), 16<<10))
	for rest := out.Snippet; len(rest) > 0; {
		n := copy(buf, rest)
		_, _ = h.Write(buf[:n])
		rest = rest[n:]
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:8])
}

func (out *GetCodeSnippetOutput) fitBody(cursor string, budget int, explicit bool) error {
	version, offset := "", 0
	if cursor != "" {
		version = out.bodyVersion()
		key, value, ok := strings.Cut(cursor, ":")
		n, err := strconv.Atoi(value)
		if !ok || key != version || err != nil || n <= 0 || n >= len(out.Snippet) || !utf8.RuneStart(out.Snippet[n]) {
			return fmt.Errorf("stale or invalid cursor, request the symbol again")
		}
		offset = n
		out.Snippet = out.Snippet[n:]
	}
	maxBytes := ledger.ByteLimit(budget)
	if len(out.Snippet) <= maxBytes && measureBudget(out, &out.BudgetUsed) <= budget {
		if !explicit {
			out.BudgetUsed = 0
		}
		return nil
	}
	if version == "" {
		version = out.bodyVersion()
	}
	out.Truncated = true
	fits := func(body string) bool {
		out.Snippet = body
		out.NextCursor = version + ":" + strconv.Itoa(offset+len(body))
		return measureBudget(out, &out.BudgetUsed) <= budget
	}
	body := fitText(out.Snippet, maxBytes, fits)
	if body == "" || !fits(body) {
		return fmt.Errorf("raise token_budget to fit snippet metadata")
	}
	return nil
}
