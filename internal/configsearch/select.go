package configsearch

import (
	"bytes"
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// Match is a single declaration. Its text is an exact span of source,
// which can be shorter than the line when other keys share the line.
type Match struct {
	qualifiers             []string
	subject                string
	Path, Scope, Key, Text string
	Line                   int
}

type support struct {
	example int // illustrative project, when an equally good primary result exists
	covered int // different requested terms across the declaration and path
	direct  int // terms in the actual key, ahead of the surrounding context
	extra   int // additional terms in the key (e.g. "helper" in "log-helper")
}

func (s support) compare(other support) int {
	return cmp.Or(cmp.Compare(s.covered, other.covered), cmp.Compare(s.direct, other.direct),
		cmp.Compare(other.extra, s.extra), cmp.Compare(other.example, s.example))
}

// Selection retains equally supported alternatives. Without a stated
// target a build default and an evaluation pin can both be correct.
type Selection struct {
	query Query
	limit int
	best  support
	hits  []Match
	more  bool
}

func (q Query) Select(limit int) *Selection {
	return &Selection{query: q, limit: limit}
}

func (s *Selection) Matches() ([]Match, bool) { return s.hits, s.more }

// Consider uses only the supplied bytes. A parse error cannot leave a
// half-interpreted file in the running selection.
func (s *Selection) Consider(fileName string, src []byte) bool {
	q := &s.query
	if !q.possible(src) {
		return true
	}
	rows, ok := parse(fileName, src)
	if !ok {
		return false
	}
	file := q.context(fileName)
	for _, row := range rows {
		score, eligible := q.score(file, row)
		if !eligible {
			continue
		}
		if !q.Scoped() && slices.ContainsFunc(file, func(w string) bool {
			switch w {
			case "demo", "sample", "samples", "examples", "docs":
				return !slices.Contains(q.words, w)
			}
			return false
		}) {
			score.example = 1
		}
		if len(s.hits) > 0 {
			switch score.compare(s.best) {
			case -1:
				continue
			case 1:
				s.hits, s.more = s.hits[:0], false
			}
		}
		s.best = score
		if len(s.hits) == s.limit {
			s.more = true
			continue
		}
		s.hits = append(s.hits, Match{
			Path: fileName, Scope: row.scope, Key: row.key, Text: row.text, Line: row.line,
			subject: row.subject, qualifiers: distinguishingWords(row, rows),
		})
	}
	return true
}

func (q *Query) context(fileName string) []string {
	file := words(fileName)
	base := strings.ToLower(path.Base(fileName))
	// Manifest identity can corroborate an ecosystem or stage named by
	// the question, but cannot supply a missing package or key.
	switch base {
	case "cargo.toml":
		file = append(file, "rust", "crate")
	case "pyproject.toml":
		file = append(file, "python")
	case "global.json":
		file = append(file, "net", "dotnet")
	case "package.json":
		file = append(file, "javascript", "js", "npm")
	}
	if containerName(base) && q.wantImage {
		file = append(file, "base")
	}
	// A directory can abbreviate a qualifier (e.g. "prod"). Allow
	// prefix evidence here only, never on a key or a package name.
	for _, w := range q.words {
		if len(w) >= 6 && slices.ContainsFunc(file, func(seg string) bool {
			return len(seg) >= 4 && len(seg) < len(w) && strings.HasPrefix(w, seg)
		}) {
			file = append(file, w)
		}
	}
	return file
}

func (q *Query) possible(src []byte) bool {
	if q.literal != "" {
		return bytes.Contains(src, []byte(q.literal))
	}
	if q.wantImage && !q.wantVersion {
		return true
	}
	if len(q.words) == 0 {
		return q.Scoped() || len(q.exact) > 0 || q.wantImage
	}
	// A directory match alone cannot qualify a declaration.
	lower := bytes.ToLower(src)
	for _, w := range q.words {
		if bytes.Contains(lower, []byte(strings.TrimSuffix(w, "s"))) {
			return true
		}
	}
	return false
}

func (q *Query) score(file []string, row declaration) (support, bool) {
	if q.literal != "" {
		return support{}, strings.Contains(row.text, q.literal)
	}
	if q.wantVersion && row.role == setting {
		return support{}, false
	}
	// A field in an example payload cannot establish a runtime
	// default. Honor explicit files, keys, versions and examples.
	if !q.Required && !q.wantVersion && len(q.exact) == 0 && !contains(q.words, "examples") {
		for part := range strings.SplitSeq(row.scope, ".") {
			if strings.EqualFold(part, "example") || strings.EqualFold(part, "examples") {
				return support{}, false
			}
		}
	}
	key := row.key
	if row.subject != "" {
		key = row.subject
	}
	if len(q.exact) > 0 {
		id, qualified := identity(key), identity(child(row.scope, row.key))
		owner := ""
		if row.role == image || row.role == version {
			owner = identity(row.scope[strings.LastIndexByte(row.scope, '.')+1:])
		}
		if !slices.ContainsFunc(q.exact, func(w string) bool {
			return w != "" && (w == id || w == qualified || w == owner)
		}) {
			return support{}, false
		}
	}
	name := words(key)
	direct := q.count(name)
	if direct == 0 {
		switch {
		case len(q.exact) > 0:
			// A qualified identifier can span key boundaries.
		case row.role == image && q.wantImage:
		case row.role == version && q.wantVersion && (q.count(words(row.scope)) > 0 || q.Scoped() && len(q.words) == 0):
		default:
			return support{}, false
		}
	}
	covered := q.count(slices.Concat(name, words(row.scope), file))
	// A named manifest and a direct match on its version key are
	// independent support. Descriptive words such as "minimum" need
	// not occur in the value (e.g. the Go directive in go.mod).
	scopedVersion := q.Scoped() && q.wantVersion && row.role == version && direct > 0
	if covered < min(2, len(q.words)) && len(q.exact) == 0 && !scopedVersion {
		return support{}, false
	}
	extra := 0
	for _, w := range name {
		if !requestWord(w) && !contains(q.words, w) {
			extra++
		}
	}
	return support{covered: covered, direct: direct, extra: extra}, true
}

func words(s string) []string {
	var out []string
	for _, part := range wordRE.FindAllString(s, -1) {
		out = append(out, strings.ToLower(part))
		for _, sub := range terms.Camel(part) {
			if len(sub) != len(part) {
				out = append(out, strings.ToLower(sub))
			}
		}
	}
	return out
}

// If a key occurs under several parents, a file anchor and key are
// insufficient. Keep the scope words that distinguish this occurrence.
// A non-nil empty slice means no single word can distinguish it.
func distinguishingWords(selected declaration, rows []declaration) []string {
	var qualifiers []string
	for _, other := range rows {
		if other.key != selected.key || other.scope == selected.scope {
			continue
		}
		if qualifiers == nil {
			qualifiers = append([]string{}, words(selected.scope)...)
		}
		shared := words(other.scope)
		qualifiers = slices.DeleteFunc(qualifiers, func(word string) bool { return slices.Contains(shared, word) })
		if len(qualifiers) == 0 {
			break
		}
	}
	return qualifiers
}

// MentionedIn requires the subject in the record itself. File overlap
// alone is not evidence that a note explains this particular setting.
func (m Match) MentionedIn(text string) bool {
	name := m.subject
	if name == "" {
		name = m.Key
	}
	if name == "version" || name == "image" {
		name = m.Scope[strings.LastIndexByte(m.Scope, '.')+1:]
	}
	var required []string
	for _, part := range terms.Words(name) {
		w := strings.ToLower(part)
		switch w {
		case "version", "pin", "tag":
			continue
		}
		required = append(required, w)
	}
	if len(required) == 0 {
		return false
	}
	body := words(text)
	if m.qualifiers != nil && !slices.ContainsFunc(m.qualifiers, func(w string) bool { return contains(body, w) }) {
		return false
	}
	for _, w := range required {
		if !contains(body, w) {
			return false
		}
	}
	return true
}
