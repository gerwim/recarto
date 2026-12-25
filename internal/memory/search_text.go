package memory

import (
	"context"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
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

// searchTextWithRefs indexes the canonical body and diagnosis with the
// complete set of references as it stands in the current write transaction.
func (e *Engine) searchTextWithRefs(ctx context.Context, c store.Conn, id, title, body, bugExtra string) (string, error) {
	refs, err := e.loadRefsTx(ctx, c, id)
	if err != nil {
		return "", err
	}
	return memtext.Extend(BuildSearchText(title, body, refs), memtext.Cause(bugExtra)), nil
}
