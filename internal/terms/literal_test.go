package terms

import (
	"strings"
	"testing"
)

func TestLiteralLookupKeepsExplicitScope(t *testing.T) {
	const phrase = "CacheClient failed: not in core.go"
	for _, tc := range [][2]string{{"\"", "\""}, {"'", "'"}, {"`", "`"}, {"“", "”"}} {
		q := "Where is " + tc[0] + phrase + tc[1] + " emitted in run.go?"
		literal, outside := LiteralLookup(q)
		if literal != phrase || strings.Contains(outside, "core.go") || !strings.Contains(outside, "run.go") {
			t.Errorf("%s: literal %q, outside %q", q, literal, outside)
		}
	}
}

func TestLiteralLookupLeavesCompetingInterpretationsAlone(t *testing.T) {
	for _, q := range []string{
		"How does 'delayed delivery' work?",
		"Where is `cancelOrder` defined?",
		"Don't find 'delayed delivery'",
		"Find all messages except 'delayed delivery'",
		"Where do 'client error' and 'server error' appear?",
		"Where is 'delayed delivery?",
		"Look for 'x'",
	} {
		if literal, outside := LiteralLookup(q); literal != "" || outside != q {
			t.Errorf("%q became %q, %q", q, literal, outside)
		}
	}
}
