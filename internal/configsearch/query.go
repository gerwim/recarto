package configsearch

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// Query separates what was requested from which files can supply it.
// Only affirmative interest in a declaration warrants a live lookup.
// A tentative lookup with no support can defer to the symbol search.
type Query struct {
	containerOnly bool
	files         []string
	words         []string
	exact         []string
	literal       string

	invalid, wantVersion, wantImage bool
	Required                        bool
	Tests, Readers                  bool
}

var (
	wordRE         = regexp.MustCompile(`[\pL\pN]+`)
	tokenRE        = regexp.MustCompile(`[\pL\pN_./@-]+`)
	keyRE          = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)+$`)
	locationRE     = regexp.MustCompile(`(?i)\b(where|what|which|find|show|locate|check|why)\b`)
	versionRE      = regexp.MustCompile(`(?i)\b(versions?|dependencies|dependency|depends?|tags?)\b`)
	versionValueRE = regexp.MustCompile(`(?i)\b(?:(?:which|what)\s+(?:[\pL\pN._/-]+\s+)?versions?|versions? (?:of|for))\b`)
	dependencyRE   = regexp.MustCompile(`(?i)\bdependenc(?:y|ies)\b`)
	pinRE          = regexp.MustCompile(`(?i)\b(pin(?:ned|ning|s)?|locked)\b`)
	configRE       = regexp.MustCompile(`(?i)\b(set|configured|defined|specif(?:y|ied)|declar(?:e|ed)|environment|env|variable|setting|default|port|image|container|dockerfile|manifest)\b`)
	codeRE         = regexp.MustCompile(`(?i)\b(function|method|class|type|interface|symbol|calls?|implementation|algorithm|parser|object|accepts?|returns?|treats?|compar(?:e|ison)|works?)\b`)
	readRE         = regexp.MustCompile(`(?i)\b(reads?|readers?|references?|consumes?|loads?|where\s+is\s+\S+\s+used)\b`)
	testRE         = regexp.MustCompile(`(?i)\b(tests?|specs?|asserts?|assertions?|code\s+checks?)\b`)
	excludeRE      = regexp.MustCompile(`(?i)\b(except|excluding|without|avoid|exclude|instead|ignore|skip|never|not)\b`)
)

// IsKey recognizes a compound name with the conventional spelling of
// an environment key. It does not imply a declaration exists.
func IsKey(name string) bool { return keyRE.MatchString(name) }

// Plan recognizes repository settings independently of code identifiers.
// A package name or a configuration path can also look like a method.
func Plan(text string) (Query, bool) {
	var q Query
	literal, outside := terms.LiteralLookup(text)
	if excludeRE.MatchString(outside) {
		return q, false
	}
	text = strings.ReplaceAll(outside, `\`, "/")
	var names []string
	shape := tokenRE.ReplaceAllStringFunc(text, func(raw string) string {
		token := strings.TrimRight(raw, ".")
		if strings.EqualFold(token, "dockerfile") || strings.EqualFold(token, "containerfile") {
			// A generic format name can describe Dockerfile.<target>.
			// A path such as ./Dockerfile remains exact.
			q.containerOnly = true
			return " "
		}
		if isFileMention(token) {
			q.invalid = q.invalid || !fs.ValidPath(strings.TrimPrefix(token, "./"))
			if !slices.Contains(q.files, token) {
				q.files = append(q.files, token)
			}
			return " "
		}
		if IsKey(token) || len(token) > 2 && strings.ContainsAny(strings.TrimPrefix(token, "."), "._-/") {
			names = append(names, token)
		}
		return raw
	})
	explicit := len(q.files) != 0 || q.containerOnly
	if literal != "" {
		// Code diagnostics remain the responsibility of LiteralLookup.
		upper := strings.ToUpper(literal)
		if !explicit && !strings.HasPrefix(upper, "ARG ") && !strings.HasPrefix(upper, "ENV ") {
			return q, false
		}
		q.literal = literal
		q.Required = true
		return q, true
	}

	q.wantVersion = versionRE.MatchString(shape)
	pin := pinRE.MatchString(shape)
	key := slices.ContainsFunc(names, IsKey)
	location := locationRE.MatchString(shape)
	config := configRE.MatchString(shape)
	if !explicit && !key && codeRE.MatchString(shape) && !pin {
		return Query{}, false
	}
	q.Required = explicit || key && pin || q.wantVersion && (pin || location && versionValueRE.MatchString(shape))
	// A dependency can describe program behaviour or a build problem.
	// Keep ordinary retrieval available on a miss, just as for package
	// names and CI actions with a possible tag after the name.
	packageHint := q.wantVersion && (len(names) != 0 || dependencyRE.MatchString(shape))
	// A reader question can name a key without mentioning its declaration.
	// Keep this tentative so an undeclared constant still gets code search.
	reader := readRE.MatchString(shape)
	keyHint := key && (config || location && reader)
	locationHint := location && (config || pin || packageHint)
	if !q.Required && !keyHint && !locationHint {
		return Query{}, false
	}
	// In a process question, "find" and "check" can describe the
	// operation itself. Keep explicit names, manifests and pins.
	if !q.Required && !pin && len(names) == 0 {
		if _, process := terms.Explanation(text); process {
			return Query{}, false
		}
	}
	q.wantVersion = q.wantVersion || pin && !key
	q.Tests, q.Readers = testRE.MatchString(shape), reader
	for _, name := range names {
		q.exact = append(q.exact, identity(name))
	}
	for _, raw := range wordRE.FindAllString(shape, -1) {
		w := strings.ToLower(raw)
		if w == "image" || w == "images" {
			q.wantImage = true
		}
		if terms.IsPromptWord(w) || requestWord(w) || slices.Contains(q.words, w) {
			continue
		}
		q.words = append(q.words, w)
	}
	return q, explicit || len(q.words) != 0 || len(q.exact) != 0 || q.wantImage
}

func isFileMention(name string) bool {
	base := strings.ToLower(path.Base(name))
	// Treat real dotenv paths as scope even though they are not read.
	return formatOf(name) != unknown || base == ".env" || strings.HasPrefix(base, ".env.") ||
		base == "package-lock.json"
}

func requestWord(s string) bool {
	switch s {
	case "version", "versions", "pin", "pins", "pinned", "pinning", "locked", "tag", "tags",
		"dependency", "dependencies", "depend", "depends", "require", "required", "requires", "range", "allow",
		"image", "images", "build", "builds", "container", "dockerfile", "package", "manifest",
		"use", "uses", "used", "runs", "run", "ships", "ship", "bundled", "installed", "include", "includes",
		"set", "configured", "defined", "specify", "specified", "declared", "referenced", "default",
		"setting", "settings", "config", "configuration", "variable", "env", "environment",
		"versioned", "test", "tests", "checks", "check", "read", "reads", "decision", "recorded", "history":
		return true
	}
	return false
}

// Punctuation in keys varies across ecosystems. Keep every component
// together when a compound identifier was explicitly supplied.
func identity(s string) string {
	return strings.ToLower(strings.Join(wordRE.FindAllString(s, -1), ""))
}

func (q Query) Scoped() bool { return len(q.files) != 0 }

// ExactPaths narrows Git discovery when every file was qualified.
// An unqualified basename can occur in more than one project.
func (q Query) ExactPaths() []string {
	if q.invalid {
		return nil
	}
	var paths []string
	for _, file := range q.files {
		if !strings.Contains(file, "/") {
			return nil
		}
		path := strings.TrimPrefix(file, "./")
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// FilePriority is only a reading order. File names never establish that
// a setting exists. Explicit paths constrain all reads, including misses.
func (q Query) FilePriority(file string) (int, bool) {
	format := formatOf(file)
	if q.invalid || format == unknown || sensitive.MatchString(file) || q.containerOnly && format != container {
		return 0, false
	}
	if q.Scoped() {
		return 1, slices.ContainsFunc(q.files, func(want string) bool {
			return file == strings.TrimPrefix(want, "./") || !strings.Contains(want, "/") && path.Base(file) == want
		})
	}
	// Generic JSON data, reports and exported histories are poor
	// substitutes for a manifest. Explicit paths bypass this preference.
	if format == jsonFile && !jsonSettings(file) && q.pathSupport(file) == 0 {
		return 0, false
	}
	score := 0
	switch format {
	case container, goMod, requirements, xmlProject, tomlFile:
		score = 2
	case jsonFile:
		if strings.HasSuffix(file, "package.json") || strings.HasSuffix(file, "composer.json") {
			score = 2
		}
	default:
		score = 1
	}
	return score + 3*q.pathSupport(file), true
}

func (q Query) pathSupport(file string) int {
	return q.count(strings.FieldsFunc(strings.ToLower(file), terms.Separator))
}

func (q Query) count(haystack []string) int {
	n := 0
	for _, w := range q.words {
		if contains(haystack, w) {
			n++
		}
	}
	return n
}

func contains(words []string, word string) bool {
	return slices.Contains(words, word) || len(word) > 3 && strings.HasSuffix(word, "s") &&
		slices.Contains(words, word[:len(word)-1])
}

// JSON can hold arbitrary data. Prefer declarations in common manifests
// and settings directories unless the caller named the file or module.
func jsonSettings(file string) bool {
	for _, w := range strings.FieldsFunc(strings.ToLower(file), terms.Separator) {
		switch w {
		case "package", "composer", "manifest", "global", "config", "configs", "configuration",
			"appsettings", "settings", "tsconfig", "version", "versions", "deno", "jsconfig":
			return true
		}
	}
	return false
}
