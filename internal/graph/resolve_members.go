package graph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Full indexes already load every call. Probe the declaration maps for
// these strategies to avoid another SQL scan of all edges for each one.
// The incremental counterparts are stratLocal, stratSelf and stratStatic.
const insertMember = `INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method) VALUES (?,?,?,?)`

func resolveLocalAndSelf(ctx context.Context, c store.Conn, m *resolveMaps) error {
	stmt, err := c.PrepareContext(ctx, insertMember)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, e := range m.calls {
		if e.syntax != "" || e.dstRecv != "" && e.dstRecv != "this" {
			continue
		}
		if e.dstRecv == "" {
			locals := m.locals[fileName{e.fileID, e.dstName}]
			if local := nearestLocal(locals, e.start, e.argCount); local != nil {
				if _, err := stmt.ExecContext(ctx, e.id, local.id, 1.0, "local"); err != nil {
					return err
				}
				foldCandidate(m, e.id, local.id, 1.0)
				continue
			}
			if slices.Contains(noBareMethods, m.files[e.fileID].lang) {
				continue
			}
		}

		// A matching parent spelling alone would conflate unrelated types.
		src := e.source
		if src == nil || src.parentID == "" {
			continue
		}
		key := memberKey{parentSegment(src.qn), e.dstName}
		for _, n := range m.members[key] {
			if n.kind != "method" && n.kind != "property" || strings.HasPrefix(n.dispatch, "explicit:") ||
				!n.accepts(e.argCount) || !m.sameOwner(src, n) {
				continue
			}
			if e.dstRecv == "this" && n.dispatch == "static" && src.dispatch != "static" {
				continue
			}
			if _, err := stmt.ExecContext(ctx, e.id, n.id, 0.95, "self"); err != nil {
				return err
			}
			foldCandidate(m, e.id, n.id, 0.95)
		}
	}
	return nil
}

// sameOwner mirrors sameOwnerSQL for a single worktree. Only C# types
// carrying the explicit partial modifier may have several declaring nodes.
func (m *resolveMaps) sameOwner(a, b *resolveNode) bool {
	if a.parentID == b.parentID {
		return a.fileID == b.fileID
	}
	return partialTypes(m.nodes[a.parentID], m.nodes[b.parentID])
}

// Mirror privateInScope by walking from the innermost declaration up to
// its enclosing types. The bound also terminates on a corrupted cycle.
func (m *resolveMaps) insideType(caller *resolveNode, typeID string) bool {
	owner := m.nodes[typeID]
	for depth := 0; caller != nil && depth < len(m.nodes); depth++ {
		if caller == owner || partialTypes(caller, owner) {
			return true
		}
		caller = m.nodes[caller.parentID]
	}
	return false
}

func partialTypes(x, y *resolveNode) bool {
	return x != nil && y != nil && strings.HasPrefix(x.dispatch, "partial:") && x.dispatch == y.dispatch && x.qn == y.qn
}

// An inner function shadows a same-named outer one. Ties follow the exact
// declaration order used by stratLocal, including declarations on one line.
func nearestLocal(nodes []*resolveNode, at int64, args int) *resolveNode {
	var best *resolveNode
	for _, n := range nodes {
		if at < n.localStart || at >= n.localEnd || !n.accepts(args) {
			continue
		}
		if best == nil || cmp.Or(
			cmp.Compare(best.localStart, n.localStart),
			cmp.Compare(n.localEnd, best.localEnd),
			cmp.Compare(n.start, best.start),
			cmp.Compare(n.id, best.id),
		) < 0 {
			best = n
		}
	}
	return best
}

func resolveStatic(ctx context.Context, c store.Conn, m *resolveMaps) error {
	stmt, err := c.PrepareContext(ctx, insertMember)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, e := range m.calls {
		// Go selectors can name packages. In Java and PHP a bound variable
		// already had typed lookup and cannot denote a namesake type.
		lang := m.files[e.fileID].lang
		if e.imported || e.syntax == "new" || e.syntax == "member" || e.dstRecv == "" ||
			lang == "go" || (lang == "java" || lang == "php") && e.bound {
			continue
		}
		parent := e.dstRecv[strings.LastIndexByte(e.dstRecv, '.')+1:]
		for _, n := range m.members[memberKey{parent, e.dstName}] {
			if n.kind == "constructor" && lang != "dart" || !n.accepts(e.argCount) || !sameLangFamily(lang, m.files[n.fileID].lang) {
				continue
			}
			if lang == "csharp" && n.dispatch != "static" && n.dispatch != "extension" {
				continue
			}
			// A bound Kotlin variable shadows a namesake type. A
			// package function can still be an extension on that variable.
			if lang == "kotlin" && e.bound && n.kind != "function" {
				continue
			}
			// For an anonymous object, require the owner as well as
			// the property. A bare variable may have the same spelling.
			if n.dispatch == "anonymous" && !strings.Contains(e.dstRecv, ".") {
				continue
			}
			if !matchesQualified(n.qn, e.dstRecv, e.dstName, e.rooted) {
				continue
			}
			if lang == "python" && n.fileID != e.fileID && m.pyClasses[fileName{e.fileID, parent}] {
				continue
			}
			if _, err := stmt.ExecContext(ctx, e.id, n.id, 0.9, "static"); err != nil {
				return err
			}
			// A duplicate was already folded at equal or higher confidence.
			foldCandidate(m, e.id, n.id, 0.9)
		}
	}
	return nil
}
