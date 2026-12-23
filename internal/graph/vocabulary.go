package graph

import (
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// In graph searches these are often part of the name of the operation,
// as in ReadAll or MatchFile. Keep them on both sides of the comparison.
func graphFiller(word string) bool {
	switch word {
	case "file", "files", "all":
		return false
	}
	return terms.IsPromptWord(word)
}

// SQLite's Porter tokenizer can retrieve regular inflections of a term.
// Give the most common forms credit during reranking as well, even with
// semantic ranking disabled. This only supplies a ranking signal.
func inflectionRoot(word string) string {
	switch {
	case len(word) < 4:
		return word
	case len(word) > 4 && (strings.HasSuffix(word, "ies") || strings.HasSuffix(word, "ied")):
		return word[:len(word)-3] + "y"
	case len(word) > 5 && strings.HasSuffix(word, "ing"):
		return word[:len(word)-3]
	case len(word) > 4 && strings.HasSuffix(word, "ed"):
		return word[:len(word)-2]
	case strings.HasSuffix(word, "sses") || strings.HasSuffix(word, "xes") || strings.HasSuffix(word, "ches") || strings.HasSuffix(word, "shes"):
		return word[:len(word)-2]
	case strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is"):
		return word[:len(word)-1]
	}
	return word
}

func sameInflection(a, b string) bool {
	if len(a) < 3 || len(b) < 3 || a[:2] != b[:2] {
		return false
	}
	// Both "policy" and "cookie" take plurals ending in "ies". Check
	// the simple plural first, before reducing "ies" to "y".
	if (strings.HasSuffix(a, "ies") && a[:len(a)-1] == b) ||
		(strings.HasSuffix(b, "ies") && b[:len(b)-1] == a) {
		return true
	}
	x, y := inflectionRoot(a), inflectionRoot(b)
	// A singular noun can itself look inflected. Removing the plural
	// ending from "strings" finds "string", which would stem to "str".
	if x == b || y == a {
		return true
	}
	// Keep "rat" and "rate" distinct. Allow a dropped silent e
	// when the longer spelling actually has a suffix (save / saving).
	return x == y || x != a && x == strings.TrimSuffix(y, "e") || y != b && y == strings.TrimSuffix(x, "e")
}

// Allow a change of part of speech when the stems agree. Short names
// and mere prefixes of unrelated identifiers need stronger evidence.
func relatedWord(term, word string) bool {
	if len(term) < 4 || len(word) < 4 || term[:4] != word[:4] {
		return false
	}
	a, b := inflectionRoot(term), inflectionRoot(word)
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) < 4 {
		return false
	}
	if suffix, ok := strings.CutPrefix(b, a); ok {
		switch suffix {
		case "er", "or", "ion", "tion", "ation", "ment", "th":
			return true
		}
	}
	// Some suffixes replace the last letter (verify/verification,
	// retrieve/retrieval, reserve/reservation). Check the complete suffix
	// to avoid crediting unrelated common prefixes.
	if len(a) < 5 {
		return false
	}
	suffix, ok := strings.CutPrefix(b, a[:len(a)-1])
	if !ok {
		return false
	}
	switch a[len(a)-1] {
	case 'y':
		return suffix == "ication" || suffix == "ier"
	case 'e':
		return suffix == "al" || suffix == "er" || suffix == "ion" || suffix == "ation"
	}
	return false
}

func codeAliases(word string) []string {
	if synonyms := graphSynonyms[word]; len(synonyms) > 0 {
		return synonyms
	}
	root := inflectionRoot(word)
	if root == word {
		return nil
	}
	if synonyms := graphSynonyms[root]; len(synonyms) > 0 {
		return synonyms
	}
	return graphSynonyms[root+"e"]
}

// Code often joins words into a single token (deepcopy, filename).
// Search for these pairs only in names so incidental words elsewhere
// in a long description do not swamp direct hits.
func conceptMatch(words []string) string {
	original := orMatch(withSynonyms(words))
	if len(words) < 2 {
		return original
	}
	pairs := make([]string, 0, len(words)-1)
	for i := 1; i < len(words); i++ {
		pairs = append(pairs, words[i-1]+words[i])
	}
	return original + " OR name: (" + orMatch(pairs) + ")"
}

// MatchesTerm applies the lexical rules used for ranking code to a pair
// of lowercase words. Process questions can also match derived action
// names. Neither mode uses embedding similarity.
func MatchesTerm(term, word string, explain bool) bool {
	q := queryWord{text: term, aliases: codeAliases(term)}
	return q.match(word, nil, explain) > 0
}
