// Package memtext derives memory search terms for writers, migrations and repair.
package memtext

import (
	"encoding/json"
	"strings"
)

// Build generates a stable sequence of distinct terms with identifier
// components and curated abbreviations.
func Build(text string) string {
	return strings.Join(expandSynonyms(Tokenize(text)), " ")
}

// Extend adds one field to an already indexed document. A migration or
// repair must preserve the terms for existing references and must not
// expand their synonyms a second time.
func Extend(index, field string) string {
	if field == "" {
		return index
	}
	seen := make(map[string]bool)
	for term := range strings.FieldsSeq(index) {
		seen[term] = true
	}
	var b strings.Builder
	b.WriteString(index)
	for _, term := range expandSynonyms(Tokenize(field)) {
		if !seen[term] {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(term)
		}
	}
	return b.String()
}

// Cause reads only the known string field from serialized bug metadata.
// A damaged or unrecognized field contributes no searchable text.
func Cause(extra string) string {
	if extra == "" || extra == "{}" {
		return ""
	}
	var fields map[string]json.RawMessage
	var cause string
	if json.Unmarshal([]byte(extra), &fields) != nil || json.Unmarshal(fields["root_cause"], &cause) != nil {
		return ""
	}
	return cause
}
