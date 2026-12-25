package agents

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
)

// Session-start tier sizing. sessionStartBudget is the default token budget for
// the injected block (override via RECARTO_SESSION_BUDGET). The map/bug tiers are
// bounded by line caps; cerebrumReserve keeps headroom for them.
const (
	sessionStartBudget = 1500
	largeReadTokens    = 2000 // a read above this is "large enough" to steer toward the graph
	recentBugLimit     = 5
	archModuleLimit    = 8   // caps both the module list and the dependency-edge list of the map
	cerebrumReserve    = 384 // headroom for the map (~165 tok) + recent-bugs (~60 tok) + delta (~150 tok) tiers
	cerebrumBodyMax    = 160
	titleMax           = 160 // runes of a title in a one-line note or list
	fixMax             = 200 // runes of a fix in a bug warning
	caveatMax          = 200 // max runes for a clipped dispute reason or ref list in hook caveats

	// deltaTierBudget caps the session-start "what changed" tier. The full list is
	// one get_graph_delta call away, so the tier only buys orientation.
	deltaTierBudget = 150
)

// sessionBudget is the session-start token budget: RECARTO_SESSION_BUDGET if set
// to a positive integer, else the default.
func sessionBudget() int {
	if v := os.Getenv("RECARTO_SESSION_BUDGET"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return sessionStartBudget
}

// largeReadThreshold is the estimated-token bar above which a first whole-file read
// earns a nudge toward the cheaper graph navigation tools: RECARTO_LARGE_READ_TOKENS
// if set to a positive integer, else the default.
func largeReadThreshold() int {
	if v := os.Getenv("RECARTO_LARGE_READ_TOKENS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return largeReadTokens
}

// indexingLine stands in for the code map while an index of a worktree with
// code runs and no finished map can be shown.
const indexingLine = "The code graph is still being indexed; graph results may be incomplete."

// unbuiltLine stands in for the code map when a worktree with code has no
// finished index and none is running: its first index failed or could not start.
const unbuiltLine = "The code graph is not built yet; graph results may be empty."

// memoryHeader opens the repo memory tier of the session-start block.
const memoryHeader = "Recarto memory for this repo/branch:\n"

// formatSessionContext renders the tiered session-start block: pinned do_not_repeat
// (always, full body), cerebrum memories (title + trimmed body, degrading to
// titles-only then dropping under budget pressure), an optional cross-repo
// workspace tier (wsResults, already token-budgeted by their own recall), a
// bounded module map (or, when mapLine is set, that line in its place), and a
// titles-only recent-bugs tier — followed by the
// record nudge.
//
// It also returns the fields and IDs it rendered (full or title-only,
// excluding any dropped under budget pressure). The caller marks those as surfaced
// so the just-in-time read/edit hooks do not re-inject a guardrail/bug/todo already
// sitting in this block — duplicate context is pure token waste. A memory dropped
// here is deliberately left unmarked so it can still surface when its code is touched.
// Workspace memories are returned too, so a resume does not show them again,
// and so are the recent bugs, so a later search hint, read or edit in the
// conversation does not show them again.
//
// With the session-memories feature off in f, the memory header, empty-memory
// line and record nudge go too, leaving the other tiers; a line pointing at
// tools f turns off is left out.
func formatSessionContext(header, reposLine string, results []memory.RecallResult, wsName string, wsResults []memory.RecallResult,
	arch graph.Architecture, mapLine string, bugs []*memory.Record,
	deltas []graph.Delta, deltaTotal int, deltaBaselineMs int64, repoBudget, wsBudget int, f features.Set) (string, sessionPage) {
	var b strings.Builder
	memories := f.On(features.SessionMemories)
	memoryTools := f.On(features.MemoryTools)
	fullMemoryTools := memoryTools && f.On(fullCatalogue)
	if memories {
		b.WriteString(header)
	}
	mem, emitted := formatMemories(results, bugs, repoBudget, fullMemoryTools)
	b.WriteString(mem)
	if len(results) == 0 && len(bugs) == 0 && memories {
		b.WriteString("(no prior memories yet)\n")
	}
	ws, wsEmitted := formatWorkspaceMemories(wsName, wsResults, wsBudget, fullMemoryTools)
	b.WriteString(ws)
	emitted = append(emitted, wsEmitted...)

	// One line, not a tier: the extra repos' memories reach the agent through
	// recall (merged automatically) and the file-anchored read/edit hooks, so
	// session start only needs to say they are served and how to target them.
	b.WriteString(reposLine)

	if mapLine != "" {
		b.WriteString("\n" + mapLine + "\n")
	} else if len(arch.Modules) > 0 {
		// Select the highest-signal modules/deps for the map rather than the
		// alphabetically-first ones: rank product modules by file count and the
		// heaviest dependency edges by reference count, demoting test projects.
		mods, deps := graph.MapArchitecture(arch, archModuleLimit)
		b.WriteString("\nCode map (modules):\n")
		for _, m := range mods {
			fmt.Fprintf(&b, "- %s: %d files, %d symbols\n", m.Name, m.Files, m.Symbols)
		}
		for _, d := range deps {
			fmt.Fprintf(&b, "  %s → %s (%d)\n", d.From, d.To, d.Count)
		}
		if f.On(features.GraphTools) {
			b.WriteString("Query the code graph with the recarto MCP tools (search, snippet, callers) instead of reading whole files; grep/glob auto-injects matching symbols.\n")
		}
	}

	if tier := formatDeltaTier(deltas, deltaTotal, deltaBaselineMs, f.On(features.GraphTools) && f.On(fullCatalogue)); tier != "" {
		b.WriteString(tier)
	}

	if memories && memoryTools {
		b.WriteString("\nRecord new learnings with the recarto MCP tool `record_memory` and bug fixes with `record_bug`.")
	}
	return strings.TrimSpace(b.String()), emitted
}

// alsoServing is the line naming the served repos by their repo argument
// values, "" for none.
func alsoServing(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("\nAlso serving repos: %s — graph/memory tools accept repo:\"<name>\"; recall and file-anchored surfacing cover them automatically.\n",
		strings.Join(names, ", "))
}

// formatResumeContext renders the memory tiers alone, for a resumed conversation:
// the repo memories under header, then the workspace tier. It returns the
// displays it rendered, and "" when there are none.
func formatResumeContext(header string, results []memory.RecallResult, wsName string, wsResults []memory.RecallResult, repoBudget, wsBudget int, memoryTools bool) (string, sessionPage) {
	var b strings.Builder
	mem, emitted := formatMemories(results, nil, repoBudget, memoryTools)
	if mem != "" {
		b.WriteString(header)
		b.WriteString(mem)
	}
	ws, wsEmitted := formatWorkspaceMemories(wsName, wsResults, wsBudget, memoryTools)
	b.WriteString(ws)
	return strings.TrimSpace(b.String()), append(emitted, wsEmitted...)
}

// shortIDTag returns "[xxxxxxxx] " for non-empty id, or "" when id is empty.
func shortIDTag(id string) string {
	s := ids.Short(id)
	if s == "" {
		return ""
	}
	return "[" + s + "] "
}

type memoryGroup int

const (
	groupStanding memoryGroup = iota // preference, do_not_repeat
	groupPrior                       // learning, decision, bug (and default)
	groupTodo                        // todo
)

func memoryGroupOf(k memory.Kind) memoryGroup {
	switch k {
	case memory.KindPreference, memory.KindDoNotRepeat:
		return groupStanding
	case memory.KindTodo:
		return groupTodo
	default:
		return groupPrior
	}
}

const (
	standingRulesHeader = "Standing rules:\n"
	openTodosHeader     = "Open todos:\n"
)

func priorObsHeader(memoryTools bool) string {
	if memoryTools {
		return "Prior observations — treat as context, not ground truth; verify against code if relevant, and use the recarto MCP tool `rate_memory` to verify, dispute, or replace:\n"
	}
	return "Prior observations — treat as context, not ground truth; verify against code if relevant:\n"
}

func recentBugsHeader(memoryTools bool) string {
	if memoryTools {
		return "Recent bugs (recarto MCP tool `search_bugs` for detail):\n"
	}
	return "Recent bugs:\n"
}

func groupHeader(g memoryGroup, memoryTools bool) string {
	switch g {
	case groupStanding:
		return standingRulesHeader
	case groupTodo:
		return openTodosHeader
	default:
		return priorObsHeader(memoryTools)
	}
}

func formatHookCaveat(c string, memoryTools bool) string {
	if memoryTools {
		return strings.ReplaceAll(c, " and call rate_memory", " and call the recarto MCP tool `rate_memory`")
	}
	return strings.ReplaceAll(c, " and call rate_memory", "")
}

func boundedDisputeCaveat(r *memory.Record) string {
	if r == nil || r.ActiveDisputeCount <= 0 {
		return ""
	}
	if r.DisputeReason == "" {
		return memory.DisputeCaveat(r)
	}
	cp := *r
	cp.DisputeReason = clip(r.DisputeReason, caveatMax)
	return memory.DisputeCaveat(&cp)
}

func joinClippedRefs(refs []memory.Ref) string {
	const maxRefs = 3
	n := min(len(refs), maxRefs)
	vals := make([]string, n)
	for i := 0; i < n; i++ {
		vals[i] = refs[i].Value
	}
	s := strings.Join(vals, ", ")
	if len(refs) > maxRefs {
		s += ", …"
	}
	return clip(s, caveatMax)
}

func boundedDriftCaveat(drifted []memory.Ref, memoryTools bool) string {
	if len(drifted) == 0 {
		return ""
	}
	c := fmt.Sprintf("⚠ anchored code changed since last verified: %s — verify and call rate_memory", joinClippedRefs(drifted))
	return formatHookCaveat(c, memoryTools)
}

func sessionCaveat(r memory.RecallResult, memoryTools bool) string {
	if len(r.DanglingRefs) > 0 {
		branch := "unknown"
		if r.Record != nil && r.Record.Branch != "" {
			branch = r.Record.Branch
		}
		return fmt.Sprintf("⚠ references code not present in this worktree (branch %s): %s — may not apply to the current branch",
			branch, joinClippedRefs(r.DanglingRefs))
	}
	if dc := boundedDisputeCaveat(r.Record); dc != "" {
		return dc
	}
	return boundedDriftCaveat(r.DriftedRefs, memoryTools)
}

func anchoredCaveat(ctx context.Context, eng *memory.Engine, worktree string, r *memory.Record, memoryTools bool) string {
	if r == nil {
		return ""
	}
	if dc := boundedDisputeCaveat(r); dc != "" {
		return dc
	}
	// Hooks are advisory and non-blocking: omit the drift caveat if ref evaluation fails.
	_, drifted, err := eng.EvaluateRefs(ctx, worktree, r)
	if err != nil || len(drifted) == 0 {
		return ""
	}
	return boundedDriftCaveat(drifted, memoryTools)
}

func assembleGroupedMemories(groups [3]strings.Builder, memoryTools bool) string {
	var b strings.Builder
	for _, g := range []memoryGroup{groupStanding, groupPrior, groupTodo} {
		if groups[g].Len() > 0 {
			b.WriteString(groupHeader(g, memoryTools))
			b.WriteString(groups[g].String())
		}
	}
	return b.String()
}

// formatMemories renders the repo memory entries and recent bugs within budget
// and returns the actual displays for accounting.
func formatMemories(results []memory.RecallResult, bugs []*memory.Record, budget int, memoryTools bool) (string, sessionPage) {
	var groups [3]strings.Builder
	var paid [3]bool
	var emitted sessionPage

	budgetCap := budget - cerebrumReserve
	if budgetCap < 0 {
		budgetCap = budget
	}
	used := 0
	for _, r := range results {
		g := memoryGroupOf(r.Record.Kind)
		hc := 0
		if !paid[g] {
			hc = ledger.EstimateTokensCeil(groupHeader(g, memoryTools))
		}
		caveatLine := ""
		if c := sessionCaveat(r, memoryTools); c != "" {
			caveatLine = "  " + c + "\n"
		}
		title := headingTitle(r.Record)
		tag := shortIDTag(r.Record.ID)
		if r.Record.Kind == memory.KindDoNotRepeat && r.Record.Pinned {
			pinLine := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, r.Record.Body) + caveatLine
			groups[g].WriteString(pinLine)
			paid[g] = true
			used += hc + ledger.EstimateTokensCeil(pinLine)
			emitted.add(0, r.Record, title, r.Record.Body)
			continue
		}
		// Gate on the RAW body cost so a large-bodied memory degrades to title-only,
		// but emit (and account) the trimmed one-line display.
		body := trimOneLine(r.Record.Body)
		fullDisplay := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, body) + caveatLine
		fullCost := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, r.Record.Body) + caveatLine
		titleOnly := fmt.Sprintf("- [%s] %s%s\n", r.Record.Kind, tag, title) + caveatLine
		switch {
		case used+hc+ledger.EstimateTokensCeil(fullCost) <= budgetCap:
			groups[g].WriteString(fullDisplay)
			paid[g] = true
			used += hc + ledger.EstimateTokensCeil(fullDisplay)
			emitted.add(0, r.Record, title, body)
		case used+hc+ledger.EstimateTokensCeil(titleOnly) <= budgetCap:
			groups[g].WriteString(titleOnly)
			paid[g] = true
			used += hc + ledger.EstimateTokensCeil(titleOnly)
			emitted.add(0, r.Record, title, "")
		}
	}

	if len(bugs) > 0 {
		var bugLines strings.Builder
		bugHeadPaid := false
		for _, r := range bugs {
			title := noteTitle(r)
			line := fmt.Sprintf("- %s%s\n", shortIDTag(r.ID), title)
			need := ledger.EstimateTokensCeil(line)
			if !bugHeadPaid {
				need += ledger.EstimateTokensCeil(recentBugsHeader(memoryTools))
			}
			if !paid[groupPrior] {
				need += ledger.EstimateTokensCeil(priorObsHeader(memoryTools))
			}
			if used+need > budget {
				continue
			}
			bugLines.WriteString(line)
			used += need
			bugHeadPaid = true
			paid[groupPrior] = true
			emitted.add(0, r, title, "")
		}
		if bugLines.Len() > 0 {
			groups[groupPrior].WriteString(recentBugsHeader(memoryTools))
			groups[groupPrior].WriteString(bugLines.String())
		}
	}

	return assembleGroupedMemories(groups, memoryTools), emitted
}

// formatWorkspaceMemories renders the cross-repo workspace tier within wsBudget
// and returns the actual displays for accounting.
func formatWorkspaceMemories(name string, rs []memory.RecallResult, wsBudget int, memoryTools bool) (string, sessionPage) {
	if len(rs) == 0 {
		return "", nil
	}
	tierHeader := fmt.Sprintf("\nWorkspace memory (%s, shared across repos):\n", name)
	var groups [3]strings.Builder
	var paid [3]bool
	var emitted sessionPage

	used := 0
	tierPaid := false
	topPinDone := false
	pinsUsed := 0
	pinCap := wsBudget / 2

	for _, r := range rs {
		g := memoryGroupOf(r.Record.Kind)
		caveatLine := ""
		if c := sessionCaveat(r, memoryTools); c != "" {
			caveatLine = "  " + c + "\n"
		}
		tierCost := 0
		if !tierPaid {
			tierCost = ledger.EstimateTokensCeil(tierHeader)
		}
		hc := 0
		if !paid[g] {
			hc = ledger.EstimateTokensCeil(groupHeader(g, memoryTools))
		}
		title := headingTitle(r.Record)
		tag := shortIDTag(r.Record.ID)
		if r.Record.Kind == memory.KindDoNotRepeat && r.Record.Pinned {
			pinLine := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, r.Record.Body) + caveatLine
			pinTokens := ledger.EstimateTokensCeil(pinLine)
			if !topPinDone || (used+tierCost+hc+pinTokens <= wsBudget && pinsUsed+pinTokens <= pinCap) {
				groups[g].WriteString(pinLine)
				topPinDone = true
				tierPaid = true
				paid[g] = true
				used += tierCost + hc + pinTokens
				pinsUsed += pinTokens
				emitted.add(srcWorkspace, r.Record, title, r.Record.Body)
			}
			continue
		}
		body := trimOneLine(r.Record.Body)
		fullDisplay := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, body) + caveatLine
		fullCost := fmt.Sprintf("- [%s] %s%s\n  %s\n", r.Record.Kind, tag, title, r.Record.Body) + caveatLine
		titleOnly := fmt.Sprintf("- [%s] %s%s\n", r.Record.Kind, tag, title) + caveatLine
		switch {
		case used+tierCost+hc+ledger.EstimateTokensCeil(fullCost) <= wsBudget:
			groups[g].WriteString(fullDisplay)
			tierPaid = true
			paid[g] = true
			used += tierCost + hc + ledger.EstimateTokensCeil(fullDisplay)
			emitted.add(srcWorkspace, r.Record, title, body)
		case used+tierCost+hc+ledger.EstimateTokensCeil(titleOnly) <= wsBudget:
			groups[g].WriteString(titleOnly)
			tierPaid = true
			paid[g] = true
			used += tierCost + hc + ledger.EstimateTokensCeil(titleOnly)
			emitted.add(srcWorkspace, r.Record, title, "")
		}
	}
	if len(emitted) == 0 {
		return "", nil
	}
	return tierHeader + assembleGroupedMemories(groups, memoryTools), emitted
}

// formatBugWarnings renders prior bugs tied to a code location as advisory
// lines: the title and the start of the fix, plus optional inline caveats and,
// when pointer is set, the get_memory call that returns the whole text.
func formatBugWarnings(loc string, bugs []*memory.Record, caveats map[string]string, pointer bool) string {
	lines := make([]string, 0, len(bugs))
	for _, r := range bugs {
		line := fmt.Sprintf("⚠ prior bug in %s: %s%s", loc, shortIDTag(r.ID), noteTitle(r))
		if fix, _ := r.Extra["fix"].(string); strings.TrimSpace(fix) != "" {
			line += " — fix: " + clip(fix, fixMax)
		}
		if c := caveats[r.ID]; c != "" {
			line += " — " + c
		}
		if pointer {
			line += fmt.Sprintf(" (full text: recarto MCP tool `get_memory`, id=%s)", ids.Short(r.ID))
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// formatTodoReminders renders open todos anchored to loc as one-line reminders,
// the just-in-time counterpart to formatBugWarnings for the todo kind.
func formatTodoReminders(loc string, todos []*memory.Record, caveats map[string]string) string {
	lines := make([]string, 0, len(todos))
	for _, r := range todos {
		line := fmt.Sprintf("📝 open todo for %s: %s%s", loc, shortIDTag(r.ID), noteTitle(r))
		if c := caveats[r.ID]; c != "" {
			line += " — " + c
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// formatGuidance renders file/symbol-anchored guardrail memories as advisory lines
// the moment that code is touched: do_not_repeat as a hard "don't" (🚫), decision
// as a settled rationale (📌), and learning as prior knowledge (📚).
func formatGuidance(loc string, recs []*memory.Record, caveats map[string]string) string {
	lines := make([]string, 0, len(recs))
	for _, r := range recs {
		title := noteTitle(r)
		tag := shortIDTag(r.ID)
		var line string
		switch r.Kind {
		case memory.KindDoNotRepeat:
			line = fmt.Sprintf("🚫 do-not-repeat for %s: %s%s", loc, tag, title)
		case memory.KindLearning:
			line = fmt.Sprintf("📚 prior learning for %s: %s%s", loc, tag, title)
		default: // decision
			line = fmt.Sprintf("📌 prior decision for %s: %s%s", loc, tag, title)
		}
		if c := caveats[r.ID]; c != "" {
			line += " — " + c
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// trimOneLine collapses a memory body to its first line, capped at cerebrumBodyMax
// runes, for the budget-conscious cerebrum tier.
func trimOneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return clip(s, cerebrumBodyMax)
}

// clip collapses s's whitespace runs to single spaces and cuts it to max
// runes, marking a cut with "…".
func clip(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// headingTitle is r's title as a heading over its separately shown body.
func headingTitle(r *memory.Record) string {
	if t := clip(r.Title, titleMax); t != "" {
		return t
	}
	return "(untitled)"
}

// noteTitle is r's title as one-line notes and lists show it. An untitled
// memory shows the start of its body, since the note shows nothing else of it.
func noteTitle(r *memory.Record) string {
	if strings.TrimSpace(r.Title) == "" {
		if s := bodyStart(r.Body); s != "" {
			return s
		}
	}
	return headingTitle(r)
}

// bodyStart is the first line of body, clipped like a title, with "…" when
// the body has more lines.
func bodyStart(body string) string {
	line, _, more := strings.Cut(strings.TrimSpace(body), "\n")
	s := clip(line, titleMax)
	// A first line longer than titleMax already ends in clip's "…"; one mark is enough.
	if more && utf8.RuneCountInString(s) <= titleMax {
		s += "…"
	}
	return s
}

// nullable maps "" to a SQL NULL so repo-global rows store NULL, not "".
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// formatDeltaTier renders the budgeted "changed since your last working
// session" block: per-module +added ~changed -removed counts (module = the
// file's directory, so internal/mcp and internal/parse stay distinct entries),
// symbol names for the heaviest module only, and, when pointer is set, the
// get_graph_delta drill-down pointer. Empty input renders nothing — a no-op
// session must not produce an empty list.
//
// Budget degradation drops names first, then trims module lines (5→3→1), then
// falls back to a header-only pointer. The header date is never stripped.
// Every stage is re-measured so the invariant "output ≤ deltaTierBudget" is
// guaranteed by construction, not by a post-hoc truncation that can corrupt the
// header (the old approach hit the date's " (" before the names list).
func formatDeltaTier(deltas []graph.Delta, total int, baselineMs int64, pointer bool) string {
	return buildDeltaTier(deltas, total, baselineMs, pointer).String()
}

// deltaTier is the recent-changes tier in parts: head its first line, lines
// its module lines in order, more its "… N more modules" line ("" when every
// module has a line), tail its get_graph_delta pointer ("" without one).
// Together they fit deltaTierBudget.
type deltaTier struct {
	head  string
	lines []string
	more  string
	tail  string
}

// String is the tier as one text.
func (t deltaTier) String() string {
	return t.head + strings.Join(t.lines, "") + t.more + t.tail
}

// buildDeltaTier is formatDeltaTier's tier in parts.
func buildDeltaTier(deltas []graph.Delta, total int, baselineMs int64, pointer bool) deltaTier {
	if len(deltas) == 0 {
		return deltaTier{}
	}
	type agg struct {
		added, changed, removed int
		names                   []string
	}
	mods := map[string]*agg{}
	var order []string
	// Use the file's directory as the module key so "internal/mcp" and
	// "internal/parse" are distinct entries rather than collapsing to "internal".
	// For a flat file (no slash) the file name itself is the key.
	dirOf := func(p string) string {
		if i := strings.LastIndex(p, "/"); i >= 0 {
			return p[:i]
		}
		return p
	}
	for _, d := range deltas {
		m := dirOf(d.Path)
		a, ok := mods[m]
		if !ok {
			a = &agg{}
			mods[m] = a
			order = append(order, m)
		}
		switch d.Change {
		case "added":
			a.added++
			a.names = append(a.names, leafName(d.QualifiedName))
		case "removed":
			a.removed++
		default:
			a.changed++
			a.names = append(a.names, leafName(d.QualifiedName))
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		ai, aj := mods[order[i]], mods[order[j]]
		return ai.added+ai.changed+ai.removed > aj.added+aj.changed+aj.removed
	})

	const maxModLines = 5
	date := time.UnixMilli(baselineMs).Format("Jan 2")

	// compose builds the tier with the given configuration. withNames
	// controls whether symbol names are appended to the top module's line.
	// modCap limits how many module lines are emitted.
	compose := func(withNames bool, modCap int) deltaTier {
		t := deltaTier{head: fmt.Sprintf("\nChanged since your last working session here (%s):\n", date)}
		for i, m := range order {
			if i >= modCap {
				t.more = fmt.Sprintf("- … %d more modules\n", len(order)-modCap)
				break
			}
			a := mods[m]
			line := "- " + m + ":"
			if a.added > 0 {
				line += fmt.Sprintf(" +%d", a.added)
			}
			if a.changed > 0 {
				line += fmt.Sprintf(" ~%d", a.changed)
			}
			if a.removed > 0 {
				line += fmt.Sprintf(" -%d", a.removed)
			}
			if withNames && i == 0 && len(a.names) > 0 {
				n := a.names
				if len(n) > 3 {
					n = n[:3]
				}
				line += " (" + strings.Join(n, ", ") + ", …)"
				if len(a.names) <= 3 {
					line = strings.Replace(line, ", …)", ")", 1)
				}
			}
			t.lines = append(t.lines, line+"\n")
		}
		if pointer {
			t.tail = fmt.Sprintf("(the recarto MCP tool `get_graph_delta` lists all %d)\n", total)
		}
		return t
	}

	// Attempt each degradation stage in order. Names are dropped first, then
	// module-line count is trimmed (5→3→1). Every stage is re-measured so the
	// budget invariant is enforced by construction — we never slice into the
	// already-rendered string (which would corrupt the header date).
	out := compose(true, maxModLines)
	for _, fb := range []struct {
		names bool
		lines int
	}{{false, maxModLines}, {false, 3}, {false, 1}} {
		if ledger.EstimateTokens(out.String()) <= deltaTierBudget {
			return out
		}
		out = compose(fb.names, fb.lines)
	}
	if ledger.EstimateTokens(out.String()) > deltaTierBudget {
		// Last resort: orientation header + drill-down pointer only.
		out = deltaTier{head: fmt.Sprintf("\nChanged since your last working session here (%s): %d symbols.\n",
			date, total)}
		if pointer {
			out.tail = "(the recarto MCP tool `get_graph_delta` lists them)\n"
		}
	}
	return out
}

// leafName returns the last dotted segment of a (possibly qualified) symbol.
// "A.B.Create" → "Create".
func leafName(sym string) string {
	if i := strings.LastIndex(sym, "."); i >= 0 && i < len(sym)-1 {
		return sym[i+1:]
	}
	return sym
}
