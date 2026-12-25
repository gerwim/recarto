// Package graph builds and queries Recarto's worktree-aware code graph over the
// shared per-repo store. It mirrors internal/memory.Engine: write side (Index/
// Reconcile) and read side (Search/TraceCallPath/Architecture/Query/Snippet). It
// is git-agnostic — callers pass the worktree and a file Source.
package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// Engine indexes files into, and answers structural queries over, the store.
type Engine struct {
	st  *store.Store
	led *ledger.Ledger
	clk clock.Clock
	reg *parse.Registry
	emb Embedder // optional semantic tier; nil => lexical-only search

	descriptions descriptionCache // bounded code embeddings for question reranking
	goMethods    goMethodCache
	searchAfter  atomic.Int64 // pause overlapping Git and search after a concurrent write

	// Background-refresh singleflight (see EnsureFresh): at most one in-flight
	// reconcile per worktree in this process; failed runs linger for a cooldown.
	freshMu   sync.Mutex
	refreshes map[string]*refreshRun
}

// New builds an Engine, compiling the parse registry (which links tree-sitter).
func New(st *store.Store, led *ledger.Ledger, clk clock.Clock) (*Engine, error) {
	reg, err := parse.NewRegistry()
	if err != nil {
		return nil, err
	}
	return &Engine{st: st, led: led, clk: clk, reg: reg}, nil
}

// Close releases the parse registry's compiled queries.
func (e *Engine) Close() { e.reg.Close() }

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// NormalizedFileHash returns a 64-bit (16 lowercase hex char) SHA-256 prefix
// of src with CRLF line endings normalized to LF.
func NormalizedFileHash(src []byte) string {
	norm := src
	if bytes.Contains(src, []byte("\r\n")) {
		norm = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
	}
	sum := sha256.Sum256(norm)
	return hex.EncodeToString(sum[:8])
}

// The indexer already has a full hash for the file freshness check.
func anchorHashFor(src []byte, fullHash string) string {
	if !bytes.Contains(src, []byte("\r\n")) {
		return fullHash[:16]
	}
	return NormalizedFileHash(src)
}

// parentSegment returns a symbol's immediate enclosing scope name: the
// second-to-last dotted segment of its qualified name (e.g. "A.B.C.method" -> "C",
// "Type.method" -> "Type", "method" -> ""). Stored on each node so the call
// resolver can match a method to its declaring type with an indexed equality
// instead of a leading-wildcard LIKE over qualified_name.
func parentSegment(qn string) string {
	last := strings.LastIndexByte(qn, '.')
	if last < 0 {
		return "" // top-level: no enclosing scope
	}
	head := qn[:last]
	if prev := strings.LastIndexByte(head, '.'); prev >= 0 {
		return head[prev+1:]
	}
	return head
}
