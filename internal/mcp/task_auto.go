package mcp

import (
	"context"
	"regexp"
	"strings"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
	"github.com/gerwim/recarto/internal/terms"
)

// Locations suffice for navigation and terse search prompts. Questions
// about outcomes need the statements that establish the answer, even
// when the caller supplied the name of the operation.
var sourceQuestion = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:how|what|when|why|which|can|will|would|do|does|did|is|are|should|explain|walk me through)\b`)

func (r taskRequest) leadNeedsPrimarySource(lead taskMatch) bool {
	return lead.hit.BehaviorMatch() || r.history || sourceQuestion.MatchString(r.code) || sourceCommand.MatchString(r.code)
}

func (r taskRequest) needsSource(lead taskMatch) bool {
	if r.in.Overview || lead.source == fileOutline {
		return false
	}
	if r.clues.Definition {
		return sourceCommand.MatchString(r.code)
	}
	if lead.source == namedTask {
		// A concrete edit needs the existing implementation. Keep generic
		// change descriptions and navigation requests on the location path.
		if edit := editCommand.FindStringSubmatch(r.code); edit != nil && lead.hit.MatchesName(edit[1]) {
			return true
		}
		// "Where does X go if ...?" asks for the result of a branch.
		// Preserve simple locations, caller lookups and definitions.
		if r.clues.Direction == "" && destinationQuestion.MatchString(r.code) {
			return true
		}
	}
	if lead.hit.BehaviorMatch() || r.history || sourceQuestion.MatchString(r.code) || sourceCommand.MatchString(r.code) {
		return true
	}
	if lead.source == rankedTask && r.clues.Direction == "" && !r.clues.WantsTests && !r.clues.TypeQuestion() && rankedWhereQuestion.MatchString(r.code) {
		return true
	}
	// Questions can start with a qualifier ("In Check(), what ...?").
	return strings.Contains(r.code, "?") && !locationQuestion.MatchString(r.code)
}

var editCommand = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:change|update|modify|fix|refactor)\s+\x60?([\pL\pN_]+(?:(?:\.|::)[\pL\pN_]+)*)`)
var sourceCommand = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:show|print|give|read)(?: me)? (?:the )?(?:source|code|implementation|body|definition)\b`)
var locationQuestion = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:where|who|locate|find|list)\b`)
var destinationQuestion = regexp.MustCompile("(?i)" + terms.RequestLead + `where (?:does|do|will|would)\b.*\b(?:when|if|and (?:what|how))\b`)
var rankedWhereQuestion = regexp.MustCompile("(?i)(?:" + terms.RequestLead + `|[.?!\n,:]\s+)where (?:does|do|did|is|are|can|will|would|should)\b`)

// Ranked alternatives are navigation aids. Only a call in the
// delivered source can turn one of them into a connected step.
func (v passageView) addAlternatives(ctx context.Context, out *TaskContextOutput, chosen []retrieval.Passage, clues graph.TaskHints, budget int) {
	shown := make([]taskMatch, 0, len(v.pool.matches))
	visible := make([]bool, len(v.pool.matches))
	for _, p := range chosen {
		shown = append(shown, v.pool.matches[p.Index])
		visible[p.Index] = true
	}
	if len(shown) == 0 {
		if len(out.Symbols) == 0 {
			return
		}
		shown = append(shown, v.pool.matches[0])
		visible[0] = true
	}
	add := func(i int) bool {
		if visible[i] {
			return true
		}
		if len(out.Symbols) >= taskSymbolLimit || !appendWithin(&out.Symbols, v.symbols[i], out, &out.BudgetUsed, budget) {
			out.Truncated = true
			return false
		}
		shown = append(shown, v.pool.matches[i])
		visible[i] = true
		return true
	}
	type pendingCall struct {
		target int
		site   retrieval.Call
	}
	var calls []pendingCall
	if len(chosen) > 0 && chosen[0].Index == 0 {
		for i, c := range v.pool.sources {
			if visible[i] || len(out.Calls)+len(calls) >= 2 || c.Definition.Text == "" {
				continue
			}
			site, ok := c.CallFrom(chosen[0])
			if !ok || !add(i) {
				continue
			}
			calls = append(calls, pendingCall{target: i, site: site})
		}
	}
	// Include the remaining ranked locations within the budget before
	// optional call-edge annotations so navigation alternatives fit.
	for i := range len(v.pool.matches) {
		if !add(i) {
			break
		}
	}
	for _, c := range calls {
		out.addPassageCall(v.symbols[0], v.symbols[c.target], c.site, budget)
	}
	if clues.ExcludeTests || len(shown) < 2 || !shown[0].hit.BehaviorMatch() || len(chosen) > 1 || out.BudgetUsed >= budget {
		return
	}
	tests, more := taskTests(ctx, shown)
	out.Truncated = out.Truncated || more || len(tests) > 1
	if len(tests) > 0 && !appendWithin(&out.Tests, tests[0], out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
}
