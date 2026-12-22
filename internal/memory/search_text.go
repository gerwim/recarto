package memory

import (
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
)

// BuildSearchText derives the common fields of a memory's lexical index.
func BuildSearchText(title, body string, refs []Ref) string {
	var b strings.Builder
	b.WriteString(title)
	b.WriteByte(' ')
	b.WriteString(body)
	for _, r := range refs {
		b.WriteByte(' ')
		b.WriteString(r.Value)
	}
	return memtext.Build(b.String())
}

func (nm NewMemory) searchText() string {
	text := BuildSearchText(nm.Title, nm.Body, nm.Refs)
	if nm.Kind == KindBug {
		cause, _ := nm.Extra["root_cause"].(string)
		return memtext.Extend(text, cause)
	}
	return text
}
