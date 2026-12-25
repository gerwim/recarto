package memory

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

var (
	quantityQuestion = regexp.MustCompile("(?i)" + terms.RequestLead + `how (long|often|many)\b`)
	amountQuestion   = regexp.MustCompile("(?i)" + terms.RequestLead + `how much ([\w-]+)(?: [\w-]+){0,2} (?:can|will|do|does|is|should|would)\b`)
	quantity         = regexp.MustCompile(`(?i)\pN|∞|\b(?:zero|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|\w+teen|` +
		`twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundred|thousand|million|billion|single|both|half|` +
		`unlimited|none|never|every|all|per|each|no|depends|as many|up to)\b`)
	duration = regexp.MustCompile(`(?i)\b(?:seconds?|minutes?|hours?|days?|weeks?|months?|years?|once|twice|` +
		`hourly|daily|weekly|monthly|annually|always|forever|immediately|indefinitely|whenever|when|while|until|as long as)\b`)

	fieldQuestion = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:what|which) (?:` +
		`is the (?:[\w-]+ ){0,3}([\w-]+) (?:for|of|on|in)|([\w-]+(?: [\w-]+){0,3}) (?:do|does|did|is|are|should))\b`)
	valueLiteral = regexp.MustCompile(`\b\w+(?:[_/]\w+)+|\pN+|\b[A-Z]{2,}\b|["\x60][^"\x60\n]+["\x60]`)
)

// These patterns locate a requested property, condition or action.
// They do not determine the subject of the search.
var (
	detailPair   = regexp.MustCompile(`(?i)\b(?:its|a|an|their|your) ([\w-]+) ([\w-]+)(?: (?:when|if|after|before|from|of|to|in|for)\b|[?.!]*$)`)
	detailEnd    = regexp.MustCompile(`(?i)\b(?:for|from|without|to) (?:[\w-]+ ){0,3}([\w-]+)[?.!]*$`)
	detailWhen   = regexp.MustCompile(`(?i)\b(?:if|after|when|once|while|unless|before)\b[^?.!]* (?:is|are|was|were|been) ([\w-]+)[?.!]*$`)
	detailOf     = regexp.MustCompile(`(?i)\bthe (?:[\w-]+ ){0,2}([\w-]+) of\b`)
	detailAction = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:when (?:do|did|can|will|should) (?:we|you|i)|who (?:can|will|should)|(?:can|do|does|should|will) [\w-]+) ([\w-]+)\b`)
)

// MissingDetail flags a short text match with no sign of the requested
// quantity, field or qualifier. Passing this check does not establish
// that the note answers the question.
func (e *Engine) MissingDetail(question, text string) bool {
	if !e.floor {
		return false
	}
	if match := quantityQuestion.FindStringSubmatch(question); match != nil {
		return !quantity.MatchString(text) && (strings.EqualFold(match[1], "many") || !duration.MatchString(text))
	}
	if m := amountQuestion.FindStringSubmatch(question); m != nil && !terms.IsPromptWord(terms.Fold(m[1])) {
		return !quantity.MatchString(text)
	}
	if e.emb != embedding.Default() {
		return false
	}
	field := fieldQuestion.FindStringSubmatch(question)
	if field == nil && !strings.HasSuffix(question, "?") {
		return false
	}
	doc := embedding.Default().Embed(text)
	if len(doc) == 0 {
		return false
	}
	ev := detailEvidence{known: make(map[string]bool), doc: doc}
	for _, word := range terms.CodeWords(text) {
		w := terms.Fold(word)
		if !terms.IsPromptWord(w) {
			ev.known[detailKey(w)] = true
			ev.words = append(ev.words, w)
		}
	}

	// An answer can name the value without spelling out its field.
	// An acronym copied from the question is not a new value.
	if field != nil {
		words := strings.Fields(strings.ToLower(field[1] + field[2]))
		if !terms.IsPromptWord(words[0]) && ev.missing(words[len(words)-1], .30) && !ev.supportsPhrase(words, text) {
			return !newLiteral(question, text)
		}
	}
	return strings.HasSuffix(question, "?") && ev.missingQualifier(question)
}

// A compound field can be paraphrased as a unit. For instance,
// "local time" gives a time zone without naming a zone. Look for an
// answer qualifying the first word of the requested field.
func (e detailEvidence) supportsPhrase(words []string, text string) bool {
	if len(words) != 2 || !e.known[detailKey(words[0])] {
		return false
	}
	model := embedding.Default()
	field := model.Embed(strings.Join(words, " "))
	var previous string
	var buf embedding.Buffer
	for _, raw := range terms.CodeWords(text) {
		w := terms.Fold(raw)
		if detailKey(w) == detailKey(words[0]) && len(previous) > 2 && !terms.IsPromptWord(previous) {
			v := buf.Embed(model, previous+" "+w)
			if len(v) > 0 && len(v) == len(field) && dotProduct(v, field) >= contextItemFloor {
				return true
			}
		}
		previous = w
	}
	return false
}

// Compare whole values so a number in an identifier cannot stand in for
// the answer. An unquoted method name alone is not a setting.
func newLiteral(question, text string) bool {
	known := make(map[string]bool)
	for _, lit := range valueLiteral.FindAllString(question, -1) {
		known[lit] = true
	}
	for _, lit := range valueLiteral.FindAllString(text, -1) {
		if !known[lit] {
			return true
		}
	}
	return false
}

// Compare singular and plural spellings without passing a truncated
// word (such as "statu") to the model.
func detailKey(w string) string {
	if len(w) >= 4 && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is") {
		return strings.TrimSuffix(w, "s")
	}
	return w
}

type detailEvidence struct {
	known map[string]bool
	doc   []float32
	words []string
}

func (e detailEvidence) missing(field string, floor float64) bool {
	field = terms.Fold(field)
	if len(field) < 3 || terms.IsPromptWord(field) || e.known[detailKey(field)] {
		return false
	}
	model := embedding.Default()
	v := model.Embed(field)
	if len(v) == 0 || len(e.doc) > 0 && dotProduct(v, e.doc) >= contextItemFloor {
		return false
	}
	var buf embedding.Buffer
	for _, word := range e.words {
		if w := buf.Embed(model, word); len(w) > 0 && dotProduct(v, w) >= floor {
			return false
		}
	}
	return true
}

// Only check qualifiers on close topic matches. Use all words for
// literal matches, but exclude the shared topic from semantic support.
func (e detailEvidence) missingQualifier(question string) bool {
	shared := make(map[string]bool)
	first := -1
	for pos, word := range terms.CodeWords(question) {
		w := detailKey(terms.Fold(word))
		if len(w) >= 2 && e.known[w] {
			if first < 0 {
				first = pos
			}
			shared[w] = true
		}
	}
	if len(shared) == 0 || strings.Contains(strings.ToLower(question), " or ") {
		return false
	}
	e.doc = nil
	e.words = slices.DeleteFunc(e.words, func(w string) bool { return shared[detailKey(w)] })
	// In "the size of X" even one match on X can obscure a
	// missing property. Require the topic to follow the whole phrase.
	if m := detailOf.FindStringSubmatchIndex(question); m != nil && first >= m[1] && e.missing(question[m[2]:m[3]], .35) {
		return true
	}
	if len(shared) < 2 {
		return false
	}
	// A possessive or indefinite article can introduce another object.
	// Avoid parsing subjects and verbs like "the app uses" as fields.
	for _, m := range detailPair.FindAllStringSubmatch(question, -1) {
		if e.missing(m[1], contextItemFloor) && e.missing(m[2], .30) {
			return true
		}
	}
	if m := detailWhen.FindStringSubmatchIndex(question); m != nil && first < m[0] && e.missing(question[m[2]:m[3]], .35) {
		return true
	}
	if m := detailEnd.FindStringSubmatch(question); m != nil && len(m[1]) >= 4 && e.missing(m[1], .30) && !e.namedPhrase(m[0]) {
		return true
	}
	// Actions are frequently paraphrased. Require stronger evidence
	// of topic overlap, tolerate weak support and skip alternatives.
	if len(shared) >= 3 {
		if m := detailAction.FindStringSubmatch(question); m != nil && e.missing(m[1], contextItemFloor) {
			return true
		}
	}
	return false
}

// Don't infer a new destination from the head noun alone when the
// note already names it with a phrase like "plain filename".
func (e detailEvidence) namedPhrase(phrase string) bool {
	var last string
	for _, word := range terms.CodeWords(phrase) {
		key := detailKey(terms.Fold(word))
		if e.known[key] && last != "" && last != key && e.known[last] {
			return true
		}
		last = key
	}
	return false
}
