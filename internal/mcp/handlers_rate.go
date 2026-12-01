package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/memory"
)

// RateReplacementInput describes an inline replacement memory for rate_memory.
type RateReplacementInput struct {
	Body    string   `json:"body" jsonschema:"replacement memory content"`
	Title   string   `json:"title,omitempty" jsonschema:"short one-line summary"`
	Kind    string   `json:"kind,omitempty" jsonschema:"memory kind (default: inherit replaced memory's kind)"`
	Files   []string `json:"files,omitempty" jsonschema:"related file paths"`
	Symbols []string `json:"symbols,omitempty" jsonschema:"related symbol names"`
	Tags    []string `json:"tags,omitempty" jsonschema:"freeform tags"`
	Global  bool     `json:"global,omitempty" jsonschema:"store repo-global instead of branch-scoped"`
	Pinned  bool     `json:"pinned,omitempty" jsonschema:"pin so it is never evicted"`
}

// RateMemoryItemInput is one rating entry in rate_memory.
type RateMemoryItemInput struct {
	ID          string                `json:"id" jsonschema:"id of the memory to rate"`
	Verdict     string                `json:"verdict" jsonschema:"verified, noisy, outdated or incorrect"`
	Reason      string                `json:"reason,omitempty" jsonschema:"required for outdated and incorrect; optional for verified and noisy"`
	Replacement *RateReplacementInput `json:"replacement,omitempty" jsonschema:"replacement memory (only with outdated or incorrect); omitting files, symbols and tags inherits refs"`
}

// RateMemoryInput is the argument to the rate_memory tool.
type RateMemoryInput struct {
	Items []RateMemoryItemInput `json:"items" jsonschema:"1 to 20 memory ratings"`
	Repo  string                `json:"repo,omitempty" jsonschema:"restrict lookup to this served repo (name or path)"`
}

// RateMemoryItemOutput is the per-item outcome of rate_memory.
type RateMemoryItemOutput struct {
	ID               string `json:"id"`
	Action           string `json:"action"`
	ReplacementID    string `json:"replacement_id,omitempty"`
	ActiveDisputes   int    `json:"active_disputes,omitempty"`
	DisputeThreshold int    `json:"dispute_threshold,omitempty"`
}

// RateMemoryOutput is the result of rate_memory.
type RateMemoryOutput struct {
	Results []RateMemoryItemOutput `json:"results"`
}

func rateMemorySchema(sv app.Served) *jsonschema.Schema {
	s := inputSchema[RateMemoryInput](sv)
	if items := s.Properties["items"]; items != nil {
		min, max := 1, 20
		items.MinItems = &min
		items.MaxItems = &max
		if itemSchema := items.Items; itemSchema != nil {
			withEnum(itemSchema, "verdict",
				string(memory.VerdictVerified),
				string(memory.VerdictNoisy),
				string(memory.VerdictOutdated),
				string(memory.VerdictIncorrect),
			)
			if rep := itemSchema.Properties["replacement"]; rep != nil {
				withEnum(rep, "kind", kindStrings(sv.Features)...)
			}
		}
	}
	return s
}

func rateMemory(ctx context.Context, a *app.App, sessionID string, in RateMemoryInput) (RateMemoryOutput, error) {
	if len(in.Items) < 1 || len(in.Items) > 20 {
		return RateMemoryOutput{}, fmt.Errorf("items must contain 1 to 20 entries (got %d)", len(in.Items))
	}

	var target *app.RepoContext
	if in.Repo != "" {
		t, err := repoTarget(a, in.Repo)
		if err != nil {
			return RateMemoryOutput{}, err
		}
		target = t
	}

	// Validate the entire batch upfront before mutating any store.
	for i, item := range in.Items {
		if strings.TrimSpace(item.ID) == "" {
			return RateMemoryOutput{}, fmt.Errorf("items[%d]: id is required", i)
		}
		v := memory.Verdict(item.Verdict)
		if !v.Valid() {
			return RateMemoryOutput{}, fmt.Errorf("items[%d]: invalid verdict %q (must be verified, noisy, outdated or incorrect)", i, item.Verdict)
		}
		if v.IsDispute() && strings.TrimSpace(item.Reason) == "" {
			return RateMemoryOutput{}, fmt.Errorf("items[%d]: reason is required for %s verdict", i, item.Verdict)
		}
		if item.Replacement != nil {
			if !v.IsDispute() {
				return RateMemoryOutput{}, fmt.Errorf("items[%d]: replacement is only valid with outdated or incorrect verdicts", i)
			}
			if strings.TrimSpace(item.Replacement.Body) == "" {
				return RateMemoryOutput{}, fmt.Errorf("items[%d]: replacement body is required", i)
			}
			if item.Replacement.Kind != "" {
				k := memory.Kind(item.Replacement.Kind)
				if !k.Valid() || k == memory.KindFeedback || (k == memory.KindTodo && !a.Features.On(features.Todos)) {
					return RateMemoryOutput{}, fmt.Errorf("items[%d]: invalid replacement kind %q", i, item.Replacement.Kind)
				}
			}
		}
	}

	type storeTarget struct {
		eng      *memory.Engine
		branch   string
		worktree string
	}
	var targets []storeTarget
	if target != nil {
		targets = []storeTarget{{eng: target.Engine, branch: target.Git.Branch, worktree: target.Git.Worktree}}
	} else {
		for _, rc := range a.AllRepos() {
			targets = append(targets, storeTarget{eng: rc.Engine, branch: rc.Git.Branch, worktree: rc.Git.Worktree})
		}
		if a.Workspace != nil {
			targets = append(targets, storeTarget{eng: a.Workspace.Engine})
		}
	}

	results := make([]RateMemoryItemOutput, 0, len(in.Items))
	mutated := false
	defer func() {
		if mutated {
			a.SignalSync()
		}
	}()
	for _, item := range in.Items {
		var itemRes memory.RateResult
		found := false
		for _, st := range targets {
			var rep *memory.RateReplacement
			if item.Replacement != nil {
				inheritRefs := item.Replacement.Files == nil &&
					item.Replacement.Symbols == nil &&
					item.Replacement.Tags == nil
				var refs []memory.Ref
				if !inheritRefs {
					refs = refsFrom(st.worktree, item.Replacement.Files, item.Replacement.Symbols, item.Replacement.Tags)
				}
				rep = &memory.RateReplacement{
					Body:        item.Replacement.Body,
					Title:       item.Replacement.Title,
					Kind:        memory.Kind(item.Replacement.Kind),
					Refs:        refs,
					InheritRefs: inheritRefs,
					Branch:      st.branch,
					Global:      item.Replacement.Global,
					Worktree:    st.worktree,
					Author:      "mcp",
					Source:      "mcp",
					Pinned:      item.Replacement.Pinned,
				}
			}
			r, err := st.eng.Rate(ctx, memory.RateInput{
				ID:          item.ID,
				SessionID:   sessionID,
				Verdict:     memory.Verdict(item.Verdict),
				Reason:      item.Reason,
				Replacement: rep,
			})
			if err != nil {
				return RateMemoryOutput{}, err
			}
			if r.Action != memory.RateActionNotFound {
				itemRes = r
				found = true
				break
			}
		}
		if !found {
			results = append(results, RateMemoryItemOutput{
				ID:     item.ID,
				Action: string(memory.RateActionNotFound),
			})
			continue
		}
		if itemRes.Action != memory.RateActionUnchanged {
			mutated = true
		}
		out := RateMemoryItemOutput{
			ID:            itemRes.ID,
			Action:        string(itemRes.Action),
			ReplacementID: itemRes.ReplacementID,
		}
		if itemRes.Action == memory.RateActionDisputed {
			out.ActiveDisputes = itemRes.ActiveDisputes
			out.DisputeThreshold = itemRes.DisputeThreshold
		}
		results = append(results, out)
	}

	return RateMemoryOutput{Results: results}, nil
}
