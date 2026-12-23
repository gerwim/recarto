package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/mcp"
	"github.com/gerwim/recarto/internal/parse/grammar"
)

// graphInfo handles commands that need neither a checkout nor a store.
func graphInfo(w io.Writer, args []string) (bool, error) {
	if len(args) == 0 {
		return true, fmt.Errorf("graph: subcommand required (languages|context|impact|search|grep|refs|callers|callees|impls|annotated|outline|arch|query|snippet)")
	}
	sub := args[0]
	if isHelpToken(sub) || containsHelpToken(coalesceValueFlags(args[1:])) {
		_, err := fmt.Fprint(w, graphUsage)
		return true, err
	}
	if sub == "languages" {
		for _, id := range grammar.IDs() {
			if _, err := fmt.Fprintf(w, "%-12s %s\n", id, strings.Join(grammar.FilePatterns(id), " ")); err != nil {
				return true, err
			}
		}
		_, err := fmt.Fprintln(w, "\n.h headers use C, C++ or Objective-C according to their syntax.")
		return true, err
	}
	return false, nil
}

// Graph dispatches a code graph subcommand.
func Graph(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	if handled, err := graphInfo(w, args); handled {
		return err
	}
	sub, rest := args[0], coalesceValueFlags(args[1:])
	if sub == "context" || sub == "impact" {
		return graphContext(ctx, a, w, sub, rest)
	}
	wt := a.Git.Worktree
	// Lazy reconcile so query results reflect the current checkout (spec §11).
	// Best-effort: a reconcile failure must not fail the query.
	_ = a.Graph.ReconcileIfStale(ctx, wt, graph.NewSource(wt), graph.WorktreeToken(ctx, wt, ""))
	switch sub {
	case "search":
		return graphSearch(ctx, a, w, wt, rest)
	case "callers", "callees":
		return graphCallersCallees(ctx, a, w, wt, sub, rest)
	case "arch":
		return graphArch(ctx, a, w, wt, rest)
	case "impls", "implementations":
		return graphImpls(ctx, a, w, wt, sub, rest)
	case "refs", "references":
		return graphRefs(ctx, a, w, wt, sub, rest)
	case "annotated", "annotations", "decorated":
		return graphAnnotated(ctx, a, w, wt, sub, rest)
	case "query":
		return graphQuery(ctx, a, w, wt, rest)
	case "grep", "content":
		return graphGrep(ctx, a, w, wt, sub, rest)
	case "outline", "file":
		return graphOutline(ctx, a, w, wt, rest)
	case "snippet":
		return graphSnippet(ctx, a, w, wt, rest)
	default:
		return fmt.Errorf("graph: unknown subcommand %q", sub)
	}
}

// graphContext uses the same scoped queries and compact JSON as MCP. Their
// own freshness checks run against the selected repositories.
func graphContext(ctx context.Context, a *app.App, w io.Writer, sub string, args []string) error {
	var words []string
	var repo, evidence string
	var budget, depth int
	var includeSnippet, overview bool
	for _, arg := range args {
		flag, value, _ := strings.Cut(arg, "=")
		if !strings.HasPrefix(flag, "--") {
			words = append(words, arg)
			continue
		}
		switch flag {
		case "--include-snippet", "--overview":
			if sub != "context" || arg != flag {
				return fmt.Errorf("graph %s: invalid %s", sub, arg)
			}
			if flag == "--overview" {
				overview = true
			} else {
				includeSnippet = true
			}
		case "--evidence":
			if sub != "context" || value == "" {
				return fmt.Errorf("graph %s: invalid %s", sub, arg)
			}
			evidence = value
		case "--repo":
			if value == "" {
				return fmt.Errorf("graph %s: --repo needs a selector", sub)
			}
			repo = value
		case "--token-budget", "--depth":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || (flag == "--depth" && sub != "impact") {
				return fmt.Errorf("graph %s: invalid %s", sub, arg)
			}
			if flag == "--depth" {
				depth = n
			} else {
				budget = n
			}
		default:
			return fmt.Errorf("graph %s: unknown flag %s", sub, flag)
		}
	}
	text := strings.Join(words, " ")
	var result any
	var err error
	if sub == "context" {
		result, err = mcp.GetTaskContext(ctx, a, mcp.TaskContextInput{
			Task: text, Repo: repo, TokenBudget: budget,
			Evidence: evidence, IncludeSnippet: includeSnippet, Overview: overview,
		})
	} else {
		result, err = mcp.AnalyzeImpact(ctx, a, mcp.AnalyzeImpactInput{Symbol: text, Repo: repo, TokenBudget: budget, Depth: depth})
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}

func graphSearch(ctx context.Context, a *app.App, w io.Writer, wt string, rest []string) error {
	var syms, qwords []string
	searchLimit := 20
	var searchKind, searchLang string
	for _, tok := range rest {
		switch {
		case strings.HasPrefix(tok, "--symbol="):
			if s := strings.TrimPrefix(tok, "--symbol="); s != "" {
				syms = append(syms, s)
			}
		case strings.HasPrefix(tok, "--kind="):
			searchKind = strings.TrimPrefix(tok, "--kind=")
		case strings.HasPrefix(tok, "--lang="):
			searchLang = strings.TrimPrefix(tok, "--lang=")
		case strings.HasPrefix(tok, "--limit="):
			if n, err := strconv.Atoi(strings.TrimPrefix(tok, "--limit=")); err == nil && n > 0 {
				searchLimit = n
			}
		default:
			qwords = append(qwords, tok)
		}
	}
	if len(qwords) == 0 && len(syms) == 0 {
		return fmt.Errorf("graph search: query terms or --symbol required (for a filter-only lookup use `graph query --kind=/--lang=`)")
	}
	res, err := a.Graph.SearchGuided(ctx, wt, strings.Join(qwords, " "), syms, searchKind, searchLang, searchLimit)
	if err != nil {
		return err
	}
	if len(res) == 0 {
		_, err := fmt.Fprintln(w, "(no matches)")
		return err
	}
	for _, r := range res {
		fmt.Fprintf(w, "• [%s] %s  %s:%d\n", r.Kind, r.QualifiedName, r.Path, r.Line)
	}
	if len(res) >= searchLimit {
		fmt.Fprintf(w, "… showing top %d (more may match); narrow with --symbol=, a kind, or more specific terms\n", searchLimit)
	}
	return nil
}

func graphCallersCallees(ctx context.Context, a *app.App, w io.Writer, wt, sub string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph %s: symbol required", sub)
	}
	dir := "callees"
	if sub == "callers" {
		dir = "callers"
	}
	sym := rest[0]
	trace, err := a.Graph.TraceCallPath(ctx, wt, sym, dir, 4, 0)
	chains, suggestions := trace.Chains, trace.Suggestions
	if err != nil {
		return err
	}
	if trace.Truncated {
		if _, err := fmt.Fprintln(w, "… trace truncated. Use a qualified symbol to narrow the results."); err != nil {
			return err
		}
	}
	if len(chains) == 0 {
		fmt.Fprintf(w, "(no symbol named %q)\n", sym)
		if len(suggestions) > 0 {
			fmt.Fprintf(w, "did you mean: %s\n", strings.Join(suggestions, ", "))
		}
		return nil
	}
	if len(chains) == 1 && len(chains[0]) == 1 {
		root := chains[0][0]
		fmt.Fprintf(w, "(no %s found for %s)\n", dir, sym)
		switch {
		case graph.IsTypeKind(root.Kind):
			fmt.Fprintf(w, "%s is a type (%s); call traces follow methods, not the declaration. Try: `graph impls %s` (implementers), `graph refs %s` (references), or `graph callers %s.<Method>`\n",
				sym, root.Kind, sym, sym, sym)
		case dir == "callers":
			fmt.Fprintf(w, "it may be an entrypoint, or callers bind dynamically and weren't statically resolved; `graph refs %s` finds the references the call edges miss.\n", leafName(sym))
		}
		return nil
	}
	if dir == "callers" {
		fmt.Fprintf(w, "callers of %s — each line reads outer caller → … → %s (left calls right):\n", sym, leafName(sym))
	} else {
		fmt.Fprintf(w, "callees of %s — each line reads %s → callee → … (left calls right):\n", sym, leafName(sym))
	}
	anyCaller, allTest := false, true
	lines := make([]string, 0, len(chains))
	counts := map[string]int{}
	for _, ch := range chains {
		if dir == "callers" && len(ch) >= 2 {
			anyCaller = true
			for _, n := range ch[1:] {
				if !n.IsTest {
					allTest = false
				}
			}
		}
		parts := formatChainParts(ch, dir == "callers")
		line := strings.Join(parts, " → ")
		if counts[line] == 0 {
			lines = append(lines, line)
		}
		counts[line]++
	}
	for _, line := range lines {
		if n := counts[line]; n > 1 {
			line += fmt.Sprintf("  (×%d)", n)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	if dir == "callers" && anyCaller && allTest {
		fmt.Fprintf(w, "note: every caller shown is test code — production may reach %s through a wrapper or sibling API; try `graph refs %s` for non-test references.\n", leafName(sym), leafName(sym))
	}
	return nil
}

func formatChainParts(ch []graph.CallNode, reverse bool) []string {
	parts := make([]string, len(ch))
	for i, n := range ch {
		label := n.Name
		if n.Resolution != "" {
			label += fmt.Sprintf(" [%s·%s]", n.Resolution, n.Confidence)
		}
		if n.Receiver != "" {
			label += " recv:" + n.Receiver
		}
		if n.IsTest {
			label += " [test]"
		}
		parts[i] = label
	}
	if reverse {
		for l, r := 0, len(parts)-1; l < r; l, r = l+1, r-1 {
			parts[l], parts[r] = parts[r], parts[l]
		}
	}
	return parts
}

func graphArch(ctx context.Context, a *app.App, w io.Writer, wt string, rest []string) error {
	scope := ""
	if len(rest) > 0 {
		scope = rest[0]
	}
	arch, err := a.Graph.Architecture(ctx, wt, scope)
	if err != nil {
		return err
	}
	mods, deps, totalMods, totalDeps, truncated := graph.BudgetArchitecture(arch, 0)
	for _, m := range mods {
		fmt.Fprintf(w, "%-20s %d files  %d symbols\n", m.Name, m.Files, m.Symbols)
	}
	for _, d := range deps {
		fmt.Fprintf(w, "  %s → %s  (%d)\n", d.From, d.To, d.Count)
	}
	if truncated {
		fmt.Fprintf(w, "… showing %d/%d modules, %d/%d deps (highest-signal); pass a path scope to drill in\n",
			len(mods), totalMods, len(deps), totalDeps)
	}
	return nil
}

func graphImpls(ctx context.Context, a *app.App, w io.Writer, wt, sub string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph %s: symbol required", sub)
	}
	dir := "down"
	implLimit := 50
	var sym []string
	for _, tok := range rest {
		switch {
		case tok == "--super" || tok == "--up":
			dir = "up"
		case strings.HasPrefix(tok, "--limit="):
			implLimit, _ = strconv.Atoi(strings.TrimPrefix(tok, "--limit="))
		case strings.HasPrefix(tok, "-"):
			continue
		default:
			sym = append(sym, tok)
		}
	}
	if implLimit <= 0 {
		implLimit = 50
	}
	rels, err := a.Graph.Implementations(ctx, wt, strings.Join(sym, " "), dir, implLimit)
	if err != nil {
		return err
	}
	if len(rels) == 0 {
		_, err := fmt.Fprintln(w, "(no matches)")
		return err
	}
	for _, r := range rels {
		name := r.QualifiedName
		if name == "" {
			name = r.Name
		}
		if r.NodeID == "" {
			// A base type can live in an SDK or an unindexed dependency.
			if _, err := fmt.Fprintf(w, "• [unresolved] %s  (no indexed definition)\n", name); err != nil {
				return err
			}
			continue
		}
		loc := r.Path
		if r.Line > 0 {
			loc = fmt.Sprintf("%s:%d", r.Path, r.Line)
		}
		switch r.Match {
		case "pointer_methods":
			loc += "  (pointer method set)"
		case "methods":
			loc += "  (value method set)"
		case "name":
			loc += "  (base matched by name only)"
		}
		if _, err := fmt.Fprintf(w, "• [%s] %s  %s\n", r.Kind, name, loc); err != nil {
			return err
		}
	}
	return nil
}

func graphRefs(ctx context.Context, a *app.App, w io.Writer, wt, sub string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph %s: symbol required", sub)
	}
	refLimit := 50
	var sym []string
	for _, tok := range rest {
		switch {
		case strings.HasPrefix(tok, "--limit="):
			refLimit, _ = strconv.Atoi(strings.TrimPrefix(tok, "--limit="))
		case strings.HasPrefix(tok, "-"):
			continue
		default:
			sym = append(sym, tok)
		}
	}
	if refLimit <= 0 {
		refLimit = 50
	}
	refs, meta, err := a.Graph.References(ctx, wt, strings.Join(sym, " "), refLimit)
	if err != nil {
		return err
	}
	if !meta.Resolved {
		fmt.Fprintf(w, "(%q did not resolve to a graph node. Matches may be unresolved names or text)\n", strings.Join(sym, " "))
	}
	if len(refs) == 0 {
		_, err := fmt.Fprintln(w, "(no references)")
		return err
	}
	for _, r := range refs {
		line := fmt.Sprintf("%s:%d  [%s]", r.Path, r.Line, r.Kind)
		if r.Match == "name" {
			line += "  [name only]"
		}
		if r.From != "" {
			line += "  from " + r.From
		}
		if r.IsTest {
			line += "  [test]"
		}
		if r.Kind == "text" && r.Text != "" {
			line += "  " + r.Text
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	if meta.Truncated {
		fmt.Fprintf(w, "… truncated at %d; raise --limit=\n", refLimit)
	}
	return nil
}

func graphAnnotated(ctx context.Context, a *app.App, w io.Writer, wt, sub string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph %s: attribute name required", sub)
	}
	annLimit := 50
	var attr []string
	for _, tok := range rest {
		switch {
		case strings.HasPrefix(tok, "--limit="):
			annLimit, _ = strconv.Atoi(strings.TrimPrefix(tok, "--limit="))
		case strings.HasPrefix(tok, "-"):
			continue
		default:
			attr = append(attr, tok)
		}
	}
	if annLimit <= 0 {
		annLimit = 50
	}
	syms, err := a.Graph.Annotated(ctx, wt, strings.Join(attr, " "), annLimit)
	if err != nil {
		return err
	}
	if len(syms) == 0 {
		_, err := fmt.Fprintln(w, "(no matches)")
		return err
	}
	for _, s := range syms {
		name := s.QualifiedName
		if name == "" {
			name = s.Name
		}
		fmt.Fprintf(w, "• [%s] %s  [%s]  %s:%d\n", s.Kind, name, s.Attribute, s.Path, s.Line)
	}
	return nil
}

func graphQuery(ctx context.Context, a *app.App, w io.Writer, wt string, rest []string) error {
	spec := graph.QuerySpec{}
	var edgeKind, edgeDir string
	var names []string
	for _, tok := range rest {
		switch {
		case strings.HasPrefix(tok, "--kind="):
			spec.Kind = strings.TrimPrefix(tok, "--kind=")
		case strings.HasPrefix(tok, "--name="):
			spec.NameLike = strings.TrimPrefix(tok, "--name=")
		case strings.HasPrefix(tok, "--path="):
			spec.Path = strings.TrimPrefix(tok, "--path=")
		case strings.HasPrefix(tok, "--lang="):
			spec.Language = strings.TrimPrefix(tok, "--lang=")
		case strings.HasPrefix(tok, "--edge="):
			edgeKind = strings.TrimPrefix(tok, "--edge=")
		case strings.HasPrefix(tok, "--edge-dir="):
			edgeDir = strings.TrimPrefix(tok, "--edge-dir=")
		case strings.HasPrefix(tok, "--limit="):
			spec.Limit, _ = strconv.Atoi(strings.TrimPrefix(tok, "--limit="))
		default:
			names = append(names, tok)
		}
	}
	if spec.NameLike == "" && len(names) > 0 {
		spec.NameLike = names[0]
	}
	if edgeKind != "" {
		spec.Edge = &graph.EdgeFilter{Kind: edgeKind, Direction: edgeDir}
	}
	nodes, err := a.Graph.Query(ctx, wt, spec)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		fmt.Fprintf(w, "• [%s] %s  %s:%d\n", n.Kind, n.QualifiedName, n.Path, n.Line)
	}
	return nil
}

func graphGrep(ctx context.Context, a *app.App, w io.Writer, wt, sub string, rest []string) error {
	var opts graph.ContentSearchOpts
	var pat []string
	for _, tok := range rest {
		switch {
		case tok == "-r" || tok == "--regex":
			opts.Regex = true
		case tok == "-i" || tok == "--ignore-case":
			opts.IgnoreCase = true
		case strings.HasPrefix(tok, "--glob="):
			opts.PathGlob = strings.TrimPrefix(tok, "--glob=")
		case strings.HasPrefix(tok, "--lang="):
			opts.Language = strings.TrimPrefix(tok, "--lang=")
		case strings.HasPrefix(tok, "--limit="):
			opts.Limit, _ = strconv.Atoi(strings.TrimPrefix(tok, "--limit="))
		case strings.HasPrefix(tok, "--max-per-file="):
			opts.MaxPerFile, _ = strconv.Atoi(strings.TrimPrefix(tok, "--max-per-file="))
		case strings.HasPrefix(tok, "--offset="):
			opts.Offset, _ = strconv.Atoi(strings.TrimPrefix(tok, "--offset="))
		default:
			pat = append(pat, tok)
		}
	}
	if len(pat) == 0 {
		return fmt.Errorf("graph %s: pattern required", sub)
	}
	matches, meta, err := a.Graph.SearchContentWithMeta(ctx, wt, strings.Join(pat, " "), opts)
	if err != nil {
		return err
	}
	if warning := meta.ReadWarning(); warning != "" {
		if _, err := fmt.Fprintln(w, warning); err != nil {
			return err
		}
	}
	if meta.Total == 0 {
		_, err := fmt.Fprintln(w, "(no matches)")
		return err
	}
	if len(matches) == 0 && !meta.Truncated {
		_, err := fmt.Fprintf(w, "(no matches at offset %d, %d total)\n", opts.Offset, meta.Total)
		return err
	}
	for _, m := range matches {
		if _, err := fmt.Fprintf(w, "%s:%d  [%s]  %s\n", m.Path, m.Line, grepAnnot(m.Kind, m.Symbol), m.Text); err != nil {
			return err
		}
	}
	if meta.Truncated {
		note := fmt.Sprintf("… showing %d of %d matches", meta.Shown, meta.Total)
		if meta.PerFileCapped {
			note += " (some files capped — raise --max-per-file=)"
		}
		note += "; page with --offset=/--limit= or narrow with --glob=/--lang="
		if _, err := fmt.Fprintln(w, note); err != nil {
			return err
		}
	}
	return nil
}

func graphOutline(ctx context.Context, a *app.App, w io.Writer, wt string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph outline: <file> required")
	}
	path := rest[0]
	syms, err := a.Graph.Outline(ctx, wt, path)
	if err != nil {
		return err
	}
	if len(syms) == 0 {
		_, err := fmt.Fprintln(w, "(no symbols — file not indexed, or path differs from the indexed relative path)")
		return err
	}
	present := make(map[string]bool, len(syms))
	for _, s := range syms {
		present[s.Name] = true
	}
	fmt.Fprintf(w, "%s\n", path)
	for _, s := range syms {
		indent := ""
		if s.ParentName != "" && present[s.ParentName] {
			indent = "  "
		}
		name := s.Name
		if sig := strings.TrimSpace(s.Signature); sig != "" && sig != s.Name {
			if len(sig) > 100 {
				sig = sig[:100] + "…"
			}
			name = sig
		}
		fmt.Fprintf(w, "%s[%s] %s  :%d\n", indent, s.Kind, name, s.StartLine)
	}
	return nil
}

func graphSnippet(ctx context.Context, a *app.App, w io.Writer, wt string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("graph snippet: <symbol> (or <file> <symbol>) required")
	}
	file, symbol := "", rest[0]
	if len(rest) > 1 {
		file, symbol = rest[0], rest[1]
	}
	res, cands, err := a.Graph.LookupSnippet(ctx, wt, file, symbol)
	if err != nil {
		return err
	}
	if res.Found {
		fmt.Fprintf(w, "// %s:%d-%d\n", res.Path, res.StartLine, res.EndLine)
		_, err := fmt.Fprintln(w, res.Snippet)
		return err
	}
	if len(cands) == 0 {
		if file != "" {
			return fmt.Errorf("graph snippet: symbol %q not found in %s", symbol, file)
		}
		fmt.Fprintf(w, "(no symbol named %q)\n", symbol)
		return nil
	}
	fmt.Fprintf(w, "%q is ambiguous. Re-run with a qualified name or ref.\n", symbol)
	for _, c := range cands {
		fmt.Fprintf(w, "• [%s] %s  %s:%d  %s\n", c.Kind, c.QualifiedName, c.Path, c.StartLine, c.Ref)
	}
	if res.Truncated {
		fmt.Fprintf(w, "(showing first %d matches)\n", len(cands))
	}
	return nil
}

// valueFlags are the graph flags that take a value. A bare occurrence of one of
// these (space form, "--kind class") is rewritten to its = form so the existing
// "--flag=" parsing in every subcommand handles it uniformly. Boolean flags
// (-r/-i/--regex/--ignore-case/--super/--up) are absent and so are never coalesced.
var valueFlags = map[string]bool{
	"--symbol": true, "--kind": true, "--lang": true, "--limit": true,
	"--glob": true, "--max-per-file": true, "--name": true, "--path": true,
	"--edge": true, "--edge-dir": true, "--offset": true,
	"--token-budget": true, "--depth": true, "--repo": true, "--evidence": true,
}

// coalesceValueFlags rewrites "--flag value" → "--flag=value" for known value
// flags, leaving "--flag=value", boolean flags, and positionals untouched. A
// trailing value flag with no following token, or one followed by another flag,
// is left as-is (it then falls through to that subcommand's own handling).
func coalesceValueFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if valueFlags[tok] && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			out = append(out, tok+"="+args[i+1])
			i++
			continue
		}
		out = append(out, tok)
	}
	return out
}

// leafName returns the last dotted segment of a (possibly qualified) symbol —
// the identifier to feed a word-boundary grep. "A.B.Create" → "Create".
func leafName(sym string) string {
	if i := strings.LastIndex(sym, "."); i >= 0 && i < len(sym)-1 {
		return sym[i+1:]
	}
	return sym
}

// grepAnnot renders a content match's enclosing-symbol tag. Indexed code lines
// carry "kind qualified.name"; lines in files the graph never parsed (config,
// docs, data) have neither, so they read as "file scope" without a stray space.
func grepAnnot(kind, symbol string) string {
	if symbol == "" {
		return "file scope"
	}
	return kind + " " + symbol
}

// isHelpToken reports whether a token requests usage.
func isHelpToken(tok string) bool {
	return tok == "help" || tok == "-h" || tok == "--help"
}

// containsHelpToken reports whether any token requests usage.
func containsHelpToken(toks []string) bool {
	for _, t := range toks {
		if isHelpToken(t) {
			return true
		}
	}
	return false
}

// graphUsage documents every subcommand and its flags. It is the CLI's only
// discoverability surface — an agent cannot read the source, so search modifiers
// (regex, ignore-case, glob) that exist on the engine must be listed here or they
// are invisible and the agent falls back to shell grep.
const graphUsage = `recarto graph <sub> — query the code graph

  languages                         list --lang IDs and recognized file names
  context <task…>                   matching code, changes, tests and memories as JSON
      --overview                    treat the task as a feature name
      --include-snippet             include the first definition if it fits
      --evidence=auto_v1            choose locations or source for the question
      --evidence=passages_v1        select source passages (omit --include-snippet)
  impact <symbol> [--depth=1..4]    likely callers and tests as JSON
      --token-budget=<n> --repo=<r>  optional for context and impact
  search <terms…> [flags]           concept/identifier search (ranked)
      --symbol=<Name>               candidate identifier you expect (repeatable; sharpens ranking)
      --kind=<k> --lang=<l>         filter by node kind / language
      --limit=<n>                   max results (default 20)
  grep <pattern> [flags]            full-text search over the whole worktree (code +
                                    config/docs/data, honoring .gitignore); each hit
                                    in indexed code shows its enclosing symbol
      -r, --regex                   treat pattern as a regular expression (RE2)
      -i, --ignore-case             case-insensitive match
      --glob=<glob>                 restrict to paths matching glob (e.g. *.cs, src/**)
      --lang=<lang>                 restrict to a language ID from graph languages
      --limit=<n>                   max matches (default 50)
      --max-per-file=<n>            max matches per file (default 5)
      --offset=<n>                  skip the first n matches (stable order; page with --offset/--limit)
  refs <symbol> [--limit=<n>]       every place a symbol is used: call sites, type usages,
                                    imports (graph edges) + a word-boundary text sweep;
                                    [test] marks hits in test code
  callers <symbol>                  who calls a function/method (reads outer caller → … → symbol)
  callees <symbol>                  what a function/method calls (reads symbol → callee → …)
  impls <type> [--super|--up] [--limit=<n>]  implementers (or supertypes) of an interface/base
  annotated <attr> [--limit=<n>]    symbols carrying an attribute/decorator
  outline <file>                    a file's symbols (kind, signature, line) in order
  arch [scope]                      module/dependency map
  query [name] [flags]              structured lookup; bare name = substring on name/qualified-name
                                    needs ≥1 of name/--kind/--lang/--path/--edge (no filter = error, not a dump)
      --kind=<k> --lang=<l>         filter by node kind / language
      --path=<p> --limit=<n>        filter by exact file path / cap results
      --edge=<kind> --edge-dir=in|out  keep only nodes with such an edge (calls, imports, …)
  snippet <symbol> | <file> <symbol>  exact source for a symbol (file optional)
                                    symbol = bare name, qualified name, or Type.Method suffix
                                    prints a // path:start-end header; overloads (one name, one file) print together

Flags accept either form: --kind=class or --kind class.

Tip: for references to a type/symbol, ` + "`refs <Name>`" + ` is the structural answer;
` + "`grep -r '\\bName\\b'`" + ` is the raw-text fallback.
`
