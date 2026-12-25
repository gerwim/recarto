package graph

import (
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// ftsText builds the FTS5 content for one symbol field: the original token plus
// its identifier-split components (split on separators, then on camel/acronym
// boundaries), de-duplicated. Storing the components lets a query for a single
// component word ("Renderer") match a PascalCase symbol ("MessageRenderer"),
// which the default unicode61 tokenizer cannot do on its own. The original token
// is kept first so an exact-name query still matches (and ranks well).
func ftsText(s string) string {
	seen := map[string]bool{}
	var parts []string
	add := func(w string) {
		lw := strings.ToLower(strings.TrimSpace(w))
		if lw == "" || seen[lw] {
			return
		}
		seen[lw] = true
		parts = append(parts, w)
	}
	add(s)
	for f := range strings.FieldsFuncSeq(s, terms.Separator) {
		add(f)
		for _, c := range terms.Camel(f) {
			add(c)
		}
		if possibleNumber([]byte(f)) {
			for _, term := range terms.IndexWords(f) {
				add(term)
			}
		}
	}
	return strings.Join(parts, " ")
}
