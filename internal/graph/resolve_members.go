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
			if local := nearestLocal(locals, e.start); local != nil {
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

		// A matching parent spelling alone would conflate unrelated types
		// and partial definitions. Require the exact contains parent.
		src := e.source
		if src == nil || src.parentID == "" {
			continue
		}
		key := memberKey{parentSegment(src.qn), e.dstName}
		for _, n := range m.members[key] {
			if n.parentID != src.parentID || n.fileID != e.fileID || n.kind != "method" && n.kind != "property" {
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

// An inner function shadows a same-named outer one. Ties follow the exact
// declaration order used by stratLocal, including declarations on one line.
func nearestLocal(nodes []*resolveNode, at int64) *resolveNode {
	var best *resolveNode
	for _, n := range nodes {
		if at < n.localStart || at >= n.localEnd {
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
		if e.syntax == "new" || e.syntax == "member" || e.dstRecv == "" {
			continue
		}
		parent := e.dstRecv[strings.LastIndexByte(e.dstRecv, '.')+1:]
		for _, n := range m.members[memberKey{parent, e.dstName}] {
			lang := m.files[e.fileID].lang
			if n.kind == "constructor" && lang != "dart" || !sameLangFamily(lang, m.files[n.fileID].lang) {
				continue
			}
			if lang == "csharp" && n.dispatch != "static" && n.dispatch != "extension" {
				continue
			}
			if !hasQualifiedSuffix(n.qn, e.dstRecv+"."+e.dstName) {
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
