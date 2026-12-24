package graph

import "strings"

type searchIntent uint8

const (
	implementationSearch searchIntent = iota
	testSearch
	typeSearch
)

// Only recognize explicit requests. A method that "tests whether" a
// condition holds or a MIME content type should keep the normal order.
// Examine whole words before splitting identifiers such as TestRunner.
func intentOf(query string) searchIntent {
	var prev string
	n := 0
	for field := range strings.FieldsSeq(query) {
		word := strings.ToLower(strings.Trim(field, "().,:;?!\"'`"))
		switch word {
		case "test", "tests":
			switch prev {
			case "which", "what", "the", "a", "any", "unit", "integration", "regression", "find", "list", "show", "related", "matching", "existing", "me", "are", "we":
				return testSearch
			}
			if word == "tests" && prev == "" {
				return testSearch
			}
		case "class", "classes", "struct", "structs", "interface", "interfaces", "enum", "trait", "type":
			switch prev {
			case "which", "what", "find", "list", "show":
				return typeSearch
			case "the", "a", "an":
				// Asking how an operation works on a type still calls for
				// the operation. Only a direct request prefers type definitions.
				if !howQuestion.MatchString(strings.TrimSpace(query)) {
					return typeSearch
				}
			}
		case "method", "function", "routine":
			return implementationSearch
		}
		prev = word
		n++
		if n == 16 {
			break
		}
	}
	return implementationSearch
}

func (intent searchIntent) filler(word string) bool {
	switch intent {
	case testSearch:
		switch word {
		case "unit", "test", "tests", "cover", "covers", "covering", "exercise", "exercises":
			return true
		}
	case typeSearch:
		switch word {
		case "class", "classes", "struct", "structs", "interface", "interfaces", "enum", "trait", "type":
			return true
		}
	}
	return false
}

// A type request should favor the declaration over a method bearing
// the same words. Other queries generally seek an implementation.
func (intent searchIntent) kindWeight(kind string) float64 {
	if intent == typeSearch {
		if IsTypeKind(kind) {
			return 1.2
		}
		return .85
	}
	if isOperationKind(kind) {
		return 1
	}
	return .75
}

func isOperationKind(kind string) bool {
	return kind == "function" || kind == "method" || kind == "constructor"
}

func (intent searchIntent) priority(r SearchResult) int {
	switch {
	case containerKinds[r.Kind]:
		return 3
	case isGeneratedPath(r.Path):
		return 2
	case r.IsTest() != (intent == testSearch):
		return 1
	}
	return 0
}

// order is a stable partition for fused results. Exact guesses supplied
// by an agent are protected unless they name a scope container.
func (intent searchIntent) order(in []SearchResult, protect map[string]bool) []SearchResult {
	if len(in) < 2 {
		return in
	}
	var counts [4]int
	tiers := make([]uint8, len(in))
	ordered := true
	for i, r := range in {
		tier := intent.priority(r)
		if tier != 0 && tier != 3 && len(protect) != 0 && protect[strings.ToLower(r.Name)] {
			tier = 0
		}
		counts[tier]++
		tiers[i] = uint8(tier)
		if i > 0 && tiers[i] < tiers[i-1] {
			ordered = false
		}
	}
	if ordered {
		return in
	}
	var next [4]int
	for tier := 1; tier < len(next); tier++ {
		next[tier] = next[tier-1] + counts[tier-1]
	}
	out := make([]SearchResult, len(in))
	for i, tier := range tiers {
		out[next[tier]] = in[i]
		next[tier]++
	}
	return out
}
