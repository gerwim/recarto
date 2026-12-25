package graph

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/terms"
)

const maxTaskClues = 12

var taskWord = regexp.MustCompile(`[\pL\pN_./-]+(?:::[\pL\pN_./-]+)*`)

// TaskHints records explicit subjects shared by search, task context and
// prompt hooks. A directional or definition request has a single subject.
type TaskHints struct {
	Names, Files []string
	Direction    string
	WantsTests   bool
	ExcludeTests bool
	Definition   bool
	Kind         string
	Relation     string
	topicName    bool
}

// ParseTask recognizes ordinary names in precise questions like "Who calls
// flush?" or "Where is flush defined?" while leaving free prose for ranking.
func ParseTask(text string) TaskHints {
	return ParseTaskRequest(terms.ParseRequest(text))
}

// ParseTaskRequest also accepts a request after removing a quoted diagnostic
// from its prose. Words inside the diagnostic must not become subject names.
func ParseTaskRequest(req terms.Request) TaskHints {
	text := req.Text
	names, files := mentionedSymbols(text)
	h := TaskHints{Names: names, Files: files, ExcludeTests: req.ExcludeTests}
	if len(names) <= 1 && !h.callQuestion(text) && !h.hierarchyQuestion(text) {
		h.definitionQuestion(text)
	}
	h.topicName = h.topicMention(text)
	if h.ExcludeTests {
		h.WantsTests = false
	} else if len(h.Names) > 0 && h.Direction == "" && !h.TypeQuestion() && intentOf(text) == testSearch {
		// A question about tests covering a named subject need not ask for
		// a direct call or a definition. Keep the tests in task evidence.
		h.WantsTests = true
	}
	return h
}

const sentenceLead = `(?:` + terms.RequestLead + `|[.?!\n,:]\s+(?:please )?(?:(?:can|could|would) you (?:please )?)?)`

var processQuestion = regexp.MustCompile(`(?i)` + sentenceLead + `(?:how|where|what|when|which|why)\s+`)
var howQuestion = regexp.MustCompile("(?i)" + sentenceLead + `how\s+`)

func (h TaskHints) unscoped(intent searchIntent) bool {
	return intent == implementationSearch && len(h.Files) == 0 && !h.Definition && !h.TypeQuestion() &&
		h.Direction == "" && !h.WantsTests
}

func (h TaskHints) process(text string, intent searchIntent) bool {
	return h.unscoped(intent) && processQuestion.MatchString(text)
}

// AllowsSuggestions keeps possible spellings supplied by an agent
// separate from an explicit subject, relation, or test request.
func (h TaskHints) AllowsSuggestions(text string) bool {
	return (len(h.Names) == 0 || h.topicName) && len(strings.Fields(text)) > 1 &&
		h.unscoped(intentOf(text))
}

// A product or protocol name can look like an identifier. In an
// implementation question with other search terms, an incidental
// namesake shouldn't force the whole answer to be about a constant.
func (h TaskHints) topicMention(text string) bool {
	if len(h.Names) != 1 || !h.process(text, intentOf(text)) {
		return false
	}
	name := h.Names[0]
	if !mixedCase(name) || strings.ContainsAny(name, "_.") || strings.Contains(text, name+"(") {
		return false
	}
	for _, quote := range []string{"`", "'", "\""} {
		if strings.Contains(text, quote+name+quote) {
			return false
		}
	}
	n := 0
	for _, word := range queryWords(strings.ReplaceAll(text, name, " "), 24) {
		if !graphFiller(word) {
			n++
		}
	}
	return n >= 2
}

func (h TaskHints) anchors(hits []SearchResult) []SearchResult {
	if h.topicName {
		return slices.DeleteFunc(hits, func(r SearchResult) bool {
			switch r.Kind {
			case "function", "method", "constructor", "binding":
				return false
			}
			return true
		})
	}
	return hits
}

const taskSubject = "[\x60'\"]?(?P<subject>[\\pL_][\\pL\\pN_]*(?:(?:::|\\.)[\\pL_][\\pL\\pN_]*)*)(?:\\(\\))?[\x60'\"]?"

var subjectBoundary = regexp.MustCompile(`(?i)^(?:\s*$|[?!.:,]|\s+(?:in|from|inside|within)\b)`)

// A bare word needs a clear boundary so "who calls payment providers?"
// cannot turn into a lookup for "payment". A named declaration can be a
// common word, as in "find the function called is".
func (h *TaskHints) subject(raw, tail, kind string) bool {
	name := canonicalSymbol(raw)
	if len(name) > 256 || !terms.IdentifierChain(name) {
		return false
	}
	if len(h.Names) == 1 {
		return h.Names[0] == name
	}
	if _, ok := parse.LangForExt(raw); ok || !subjectBoundary.MatchString(tail) {
		return false
	}
	// Capitalization in subject position can distinguish File from file.
	if kind == "" && terms.IsPromptWord(name) {
		return false
	}
	h.Names = []string{name}
	return true
}

// mentionedSymbols extracts code-shaped identifiers and repo-relative source paths.
// Stop at the same bounded number of clues for search, task context
// and automatic prompt hints. A phrase in backticks is not a name.
func mentionedSymbols(text string) (names, files []string) {
	text = strings.ReplaceAll(text, `\`, "/")
	for offset := 0; offset < len(text); {
		loc := taskWord.FindStringIndex(text[offset:])
		if loc == nil {
			break
		}
		start, end := offset+loc[0], offset+loc[1]
		offset = end
		raw := strings.TrimRight(text[start:end], ".")
		if len(raw) < 2 || len(raw) > 256 {
			continue
		}
		call := end < len(text) && text[end] == '('
		quoted := start > 0 && end < len(text) && text[start-1] == '`' && text[end] == '`'
		if !quoted && !call && isFlagValue(text, start) {
			continue
		}
		// Check call and Rust path syntax before treating a final
		// segment like "go" or "rs" as a source extension.
		word := strings.ReplaceAll(raw, "::", ".")
		if _, ok := parse.LangForExt(raw); ok && !call && word == raw {
			file := path.Clean(raw)
			if !path.IsAbs(file) && file != ".." && !strings.HasPrefix(file, "../") && !slices.Contains(files, file) {
				files = append(files, file)
			}
		} else if !quoted && !call && word == raw && isNonCodeFilename(raw) {
			continue
		} else if terms.IdentifierChain(word) &&
			(quoted || call || strings.ContainsAny(word, "_.") || mixedCase(word)) && !slices.Contains(names, word) {
			names = append(names, word)
		}
		if len(names)+len(files) == maxTaskClues {
			break
		}
	}
	return names, files
}

func mixedCase(word string) bool {
	lower := false
	for _, r := range word {
		if lower && unicode.IsUpper(r) {
			return true
		}
		lower = lower || unicode.IsLower(r)
	}
	return false
}

// isFlagValue reports whether text[start:] immediately follows the '=' of a
// CLI option token such as --output=file.txt or -o=file.txt, rather than a
// code assignment like x=Foo.Bar or x-y=Foo.Bar.
func isFlagValue(text string, start int) bool {
	if start < 3 || text[start-1] != '=' {
		return false
	}
	j := start - 1
	for j > 0 {
		r, width := utf8.DecodeLastRuneInString(text[:j])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			j -= width
			continue
		}
		break
	}
	flagToken := text[j : start-1]
	name := strings.TrimLeft(flagToken, "-")
	dashes := len(flagToken) - len(name)
	if dashes < 1 || dashes > 2 || name == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(name)
	if !unicode.IsLetter(first) {
		return false
	}
	if j == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:j])
	return unicode.IsSpace(prev) || prev == '(' || prev == '[' || prev == '"' || prev == '\'' || prev == '`'
}

// isNonCodeFilename reports whether a bare dotted token is an unindexed
// document, manifest, data, image or archive filename (such as file.txt,
// README.md, config.yaml or Cargo.toml) rather than a qualified symbol.
// Extensions that double as common method names (.zip, .lock, .log, .json)
// are excluded except for well-known manifest basenames.
func isNonCodeFilename(raw string) bool {
	if strings.Contains(raw, "/") {
		return false
	}
	switch strings.ToLower(raw) {
	case "package.json", "tsconfig.json", "jsconfig.json", "composer.json",
		"global.json", "appsettings.json", "deno.json",
		"go.mod", "go.sum",
		"cargo.lock", "gemfile.lock", "poetry.lock", "yarn.lock", "uv.lock":
		return true
	}
	dot := strings.LastIndexByte(raw, '.')
	if dot <= 0 || dot == len(raw)-1 {
		return false
	}
	ext := raw[dot+1:]
	for _, r := range ext {
		if unicode.IsUpper(r) {
			return false
		}
	}
	switch ext {
	case "txt", "md", "markdown", "rst", "adoc",
		"csv", "tsv",
		"yaml", "yml", "toml", "ini", "cfg", "conf", "properties",
		"csproj", "fsproj", "vbproj", "sln", "props", "targets", "gradle",
		"pdf", "png", "jpg", "jpeg", "gif", "webp", "svg", "ico",
		"tar", "gz", "tgz", "bz2", "xz", "wasm", "exe", "dll", "dylib":
		return true
	}
	return false
}

// WithoutSubjects removes resolved identifiers from a question using
// the same token boundaries as ParseTask. A short name such as Get must
// not erase part of a different identifier such as GetCounts.
func WithoutSubjects(text string, names []string) string {
	if len(names) == 0 {
		return text
	}
	return taskWord.ReplaceAllStringFunc(text, func(token string) string {
		if slices.Contains(names, canonicalSymbol(strings.TrimRight(token, "."))) {
			return " "
		}
		return token
	})
}
