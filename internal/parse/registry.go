// Package parse turns source files into a normalized symbol/edge graph using
// Tree-sitter. Every allocating C object (parser, tree, query, query cursor)
// is closed here. The grammar package holds only static language descriptors.
package parse

import (
	"fmt"
	"sync"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

// Registry compiles each language's query on first use. Different languages
// can compile concurrently. Each parse owns its parser, tree and cursor.
type Registry struct {
	mu      sync.RWMutex // a query must stay alive for the entire parse
	queries map[string]*languageQuery
}

type languageQuery struct {
	once sync.Once
	q    *sitter.Query
	err  error
}

// NewRegistry does no compilation. Hooks that never parse a file pay no
// grammar compilation cost, regardless of how many languages we support.
func NewRegistry() (*Registry, error) {
	r := &Registry{queries: make(map[string]*languageQuery)}
	for _, id := range grammar.IDs() {
		r.queries[id] = &languageQuery{}
	}
	return r, nil
}

// query is called with r.mu held for reading.
func (r *Registry) query(lang string) (*sitter.Query, error) {
	slot := r.queries[lang]
	if slot == nil {
		return nil, fmt.Errorf("parse: unsupported language %q", lang)
	}
	slot.once.Do(func() {
		src, err := querySource(lang)
		if err != nil {
			slot.err = err
			return
		}
		q, qErr := sitter.NewQuery(grammar.Lookup(lang), src)
		if qErr != nil {
			slot.err = fmt.Errorf("parse: compile %s query: %v", lang, qErr)
			return
		}
		slot.q = q
	})
	return slot.q, slot.err
}

// Close waits for in-flight parses before releasing their compiled queries.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for lang, slot := range r.queries {
		if slot.q != nil {
			slot.q.Close()
		}
		r.queries[lang] = &languageQuery{}
	}
}

// LangForExt returns the language id for a path, or ok=false.
func LangForExt(path string) (string, bool) { return grammar.ForPath(path) }
