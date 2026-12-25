package graph

import (
	"regexp"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/terms"
)

// Only treat a word as the requested operation when the sentence puts
// it directly after a usage lead. An object elsewhere can be an input,
// an output, or something the user explicitly wants to avoid.
var (
	operationLead     = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:(?:where|how) (?:do|can|should|would|could) (?:i|we|you|one)|(?:which|what) (?:function|method|routine|operation|api))\s+`)
	omittedAction     = regexp.MustCompile(`(?i)\s+(?:without|instead of|rather than)\s+([a-z]+ing)\b`)
	exampleQuestion   = regexp.MustCompile(`(?i)\b(?:examples?|samples?|benchmarks?|bench(?:es)?|snippets?|demos?|tutorials?)\b`)
	testTopicQuestion = regexp.MustCompile(`(?i)\b(?:tests?|testing|harness|mocks?|mocking|assert(?:ions?)?)\b`)
)

// An example or internal test-helper module can name the exact behavior
// it exercises while the library implements it under a shorter name.
// Reconsider the lead only when a secondary path would anchor an
// implementation answer. Preserve usage requests and explicit examples.
func (q conceptQuery) preferLibrary(ranked []*conceptHit) {
	if len(ranked) < 2 || !q.openQuestion() || !IsSecondaryLibraryPath(ranked[0].result.Path, q.text) ||
		!processQuestion.MatchString(q.text) || operationLead.MatchString(q.text) {
		return
	}
	top := productionHits(ranked[:min(questionPage+1, len(ranked))])
	next := 0
	for i, h := range top {
		if IsSecondaryLibraryPath(h.result.Path, q.text) {
			continue
		}
		// Stable partition of the first page and one alternate. Scores belong to
		// positions, as in preferOperation.
		for j := i; j > next; j-- {
			a, b := top[j-1], top[j]
			a.result.Score, b.result.Score = b.result.Score, a.result.Score
			top[j-1], top[j] = b, a
		}
		next++
	}
}

// IsSecondaryLibraryPath reports whether path lives under an example,
// snippet, demo, tutorial, benchmark, or internal test-helper directory
// that was not asked for in question.
func IsSecondaryLibraryPath(path, question string) bool {
	if path == "" {
		return false
	}
	checkExamples := !exampleQuestion.MatchString(question)
	checkTesting := !testTopicQuestion.MatchString(question)
	if !checkExamples && !checkTesting {
		return false
	}
	for {
		dir, rest, ok := strings.Cut(path, "/")
		if !ok {
			return false
		}
		switch strings.ToLower(dir) {
		case "example", "examples", "sample", "samples", "bench", "benches", "benchmark", "benchmarks",
			"snippet", "snippets", "demo", "demos", "tutorial", "tutorials":
			if checkExamples {
				return true
			}
		case "testing", "testutil", "testutils", "test_utils", "test-utils",
			"testhelper", "testhelpers", "test_helpers", "test-helpers":
			if checkTesting {
				return true
			}
		}
		path = rest
	}
}

func (q conceptQuery) openQuestion() bool {
	return q.question && len(q.files) == 0 && q.hints.unscoped(q.intent) &&
		(len(q.hints.Names) == 0 || q.hints.topicName)
}

func (q conceptQuery) implementationQuestion() bool {
	return q.openQuestion() && processQuestion.MatchString(q.text) && !operationLead.MatchString(q.text)
}

func typeDeclarationStub(r SearchResult) bool {
	if r.form != parse.BodyUnknown {
		return false
	}
	p := strings.ToLower(r.Path)
	return strings.HasSuffix(p, ".d.ts") || strings.HasSuffix(p, ".d.mts") ||
		strings.HasSuffix(p, ".d.cts") || strings.HasSuffix(p, ".pyi")
}

// Ambient type-declaration stub files (.d.ts, .pyi) carry signatures and
// doc comments without executable bodies. On an implementation question,
// keep concrete tier-0 definitions ahead of bodyless stubs while retaining
// stubs when no executable code matched.
func (q conceptQuery) preferExecutableDefinitions(ranked []*conceptHit) {
	if len(ranked) < 2 || !q.implementationQuestion() {
		return
	}
	top := productionHits(ranked[:min(questionWindow, len(ranked))])
	hasStub, hasExec := false, false
	for _, h := range top {
		if typeDeclarationStub(h.result) {
			hasStub = true
		} else {
			hasExec = true
		}
	}
	if !hasStub || !hasExec {
		return
	}
	next := 0
	for i, h := range top {
		if typeDeclarationStub(h.result) {
			continue
		}
		for j := i; j > next; j-- {
			a, b := top[j-1], top[j]
			a.result.Score, b.result.Score = b.result.Score, a.result.Score
			top[j-1], top[j] = b, a
		}
		next++
	}
}

// Favor the requested operation among names in the same scope on
// the first page. Shared spelling is a ranking signal, never a link.
// Keep both results and the original score distribution. In particular,
// never use this to introduce a result for a negative term.
func (q conceptQuery) preferOperation(ranked []*conceptHit) {
	if len(ranked) < 2 || len(q.words) < 3 || q.explain || !q.openQuestion() {
		return
	}
	lead := ranked[0].result
	if !isOperationKind(lead.Kind) || ValueTier(lead) != 0 {
		return
	}
	start := operationLead.FindStringIndex(q.text)
	if start == nil {
		return
	}

	r := newConceptRanker(q, nil)
	title := searchWords(lead.Name, 12)
	matched := r.matching(title)
	if matched == 0 {
		return
	}
	var positive topicWords
	omit := omittedAction.FindStringSubmatchIndex(q.text)
	if omit != nil {
		// "without resolving ..." can make resolve outrank absolute.
		// Only prefer a name supported by the affirmative clause, and
		// only if the current name denotes just the excluded operation.
		if len(title) != 1 || !sameInflection(strings.ToLower(q.text[omit[2]:omit[3]]), title[0]) {
			return
		}
		positive = r.matching(queryWords(q.text[:omit[0]], 96))
		if positive == 0 || matched&positive != 0 {
			return
		}
	} else {
		words := strings.Fields(q.text[start[1]:])
		// Require the verb to be the very first term and absent from the lead.
		if len(words) == 0 || !strings.EqualFold(words[0], q.words[0]) || matched&1 != 0 {
			return
		}
	}

	owner := strings.TrimSuffix(lead.QualifiedName, lead.Name)
	for i := 1; i < min(questionPage, len(ranked)); i++ {
		c := ranked[i].result
		if !isOperationKind(c.Kind) || ValueTier(c) != 0 || lead.Path != c.Path ||
			lead.fileHash != c.fileHash || lead.Language != c.Language ||
			owner != strings.TrimSuffix(c.QualifiedName, c.Name) {
			continue
		}
		name := searchWords(c.Name, 12)
		support := r.matching(name)
		if omit != nil {
			if support&positive == 0 || support&matched != 0 {
				continue
			}
		} else {
			// The requested verb must add to the existing title evidence.
			if len(name) == 0 || matched&^support != 0 {
				continue
			}
			if verb := q.words[0]; verb != name[0] && !sameInflection(verb, name[0]) {
				continue
			}
		}
		top, alt := ranked[0], ranked[i]
		top.result.Score, alt.result.Score = alt.result.Score, top.result.Score
		ranked[0], ranked[i] = alt, top
		return
	}
}
