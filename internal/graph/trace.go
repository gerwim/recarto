package graph

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// maxReceiverLen caps the receiver disambiguator shown per hop. Receivers are
// hints ("called on `builder`"), not source to read — a multi-line lambda chain
// captured as a receiver (common in fluent builders) would otherwise dump
// kilobytes per hop. We collapse whitespace and truncate.
const maxReceiverLen = 48

// maxAmbiguousStarts bounds how many same-named definitions we aggregate when a
// bare (unqualified) symbol is traced. Output is already capped by fanout/budget;
// this just bounds the start-set SQL.
const maxAmbiguousStarts = 128

// compactReceiver renders a receiver expression as a single-line, length-capped
// disambiguator. Whitespace runs (incl. newlines) collapse to one space.
func compactReceiver(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxReceiverLen {
		s = string(r[:maxReceiverLen-1]) + "…"
	}
	return s
}

// CallNode is one hop in a call chain.
type CallNode struct {
	IsTest        bool // includes tests embedded in source files
	NodeID        string
	Name          string
	QualifiedName string
	CallLine      int    // line of the connecting call in the caller, zero on the root
	Kind          string // node kind (method, class, interface, …); set on the root
	Path          string
	Line          int
	Resolution    string // local|self|import|typed|static|iface|name|ctor ("" for root)
	Confidence    string // high|medium|low ("" for root)
	Receiver      string // receiver expression for an ambiguous hop, else ""
}

// IsTypeKind reports whether a node kind is a type declaration rather than a
// callable. Call edges target callables (methods/functions), so tracing a type
// yields no callers/callees — "who uses this type" is answered by impls/grep, and
// callers know to steer there when the traced root is one of these kinds.
func IsTypeKind(kind string) bool {
	switch kind {
	case "class", "interface", "record", "struct", "enum", "type", "trait":
		return true
	}
	return false
}

// confLabel buckets a candidate confidence into a verbalizable band.
func confLabel(c float64) string {
	switch {
	case c >= 0.8:
		return "high"
	case c >= 0.4:
		return "medium"
	default:
		return "low"
	}
}

// CallTrace contains real graph paths. Truncated covers all graph limits,
// including the number of matching roots and the number of hops or alternatives.
type CallTrace struct {
	Chains      [][]CallNode
	Suggestions []string
	Truncated   bool
}

// TraceCallPath follows calls from a name, aggregating the first hop across
// overloads. A confidence floor of zero admits uncertain calls as leaves.
func (e *Engine) TraceCallPath(ctx context.Context, worktree, symbol, direction string, depth int, minConf float64) (CallTrace, error) {
	if direction == "" {
		direction = "callees"
	}
	if direction != "callees" && direction != "callers" {
		return CallTrace{}, fmt.Errorf("direction must be callers or callees")
	}
	if !(minConf >= 0 && minConf <= 1) {
		return CallTrace{}, fmt.Errorf("min_confidence must be between 0 and 1")
	}
	if depth <= 0 {
		depth = 3
	}
	symbol = ReferenceName(symbol)
	var out CallTrace
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		defs, more, err := definitionRows(ctx, db, worktree, "", symbol, maxAmbiguousStarts)
		if err != nil || len(defs) == 0 {
			return err
		}
		out.Truncated = more
		starts := make([]CallNode, len(defs))
		for i, def := range defs {
			starts[i] = CallNode{NodeID: def.id, Name: def.name, QualifiedName: def.QualifiedName,
				Kind: def.Kind, Path: def.Path, Line: def.StartLine, IsTest: def.isTest}
		}
		query := callQuery{worktree: worktree, direction: direction, minConfidence: minConf, limit: 25}
		return out.expand(ctx, db, query, starts, symbol, depth)
	})
	if err != nil {
		return CallTrace{}, err
	}
	if len(out.Chains) > 0 {
		_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
		return out, nil
	}

	// Suggest similar names only when the root could not be resolved. A
	// resolved symbol with no usable edges has one chain containing the root.
	if strings.HasPrefix(symbol, "ref:") {
		return out, nil
	}
	hits, err := e.SearchGuided(ctx, worktree, symbol, []string{symbol}, "", "", TraceSuggestions)
	if err != nil {
		return CallTrace{}, err
	}
	for _, r := range hits {
		out.Suggestions = append(out.Suggestions, r.Name)
	}
	return out, nil
}

type traceBranch struct {
	row     int
	ids     []string
	visited map[string]bool
}

// Spend the node budget breadth first, so that one branch cannot starve the
// other direct calls. The best child extends its parent's row. Additional
// children get new rows after the other direct calls, leaving useful prefixes
// when the agent's response budget fits only a handful of chains.
func (out *CallTrace) expand(ctx context.Context, db store.Conn, query callQuery, starts []CallNode, symbol string, depth int) error {
	head := starts[0]
	if len(starts) > 1 {
		head = CallNode{Name: symbol, Kind: commonKind(starts)}
	}
	out.Chains = [][]CallNode{{head}}
	first := traceBranch{visited: make(map[string]bool, len(starts))}
	for _, n := range starts {
		first.ids = append(first.ids, n.NodeID)
		first.visited[n.NodeID] = true
	}

	remaining := 40
	frontier := []traceBranch{first}
	for ; depth > 0 && len(frontier) > 0; depth-- {
		var deeper []traceBranch
		for _, branch := range frontier {
			query.limit = min(query.limit, remaining)
			next, more, err := query.neighbors(ctx, db, branch.ids, branch.visited)
			if err != nil {
				return err
			}
			out.Truncated = out.Truncated || more
			if more && remaining == 0 {
				return nil
			}
			remaining -= len(next)
			path := out.Chains[branch.row]
			for i, node := range next {
				row := branch.row
				if i > 0 {
					row = len(out.Chains)
					out.Chains = append(out.Chains, nil)
				}
				out.Chains[row] = append(path[:len(path):len(path)], node)
				if depth == 1 || node.Confidence == "low" {
					continue
				}
				seen := maps.Clone(branch.visited)
				seen[node.NodeID] = true
				deeper = append(deeper, traceBranch{row: row, ids: []string{node.NodeID}, visited: seen})
			}
		}
		frontier = deeper
	}
	return nil
}

// commonKind returns the shared node kind across a set of same-named definitions,
// or "" when they disagree. Used to label a virtual aggregate root so a type
// dead-end stays detectable even when a bare name resolves to several nodes.
func commonKind(nodes []CallNode) string {
	if len(nodes) == 0 {
		return ""
	}
	k := nodes[0].Kind
	for _, n := range nodes[1:] {
		if n.Kind != k {
			return ""
		}
	}
	return k
}
