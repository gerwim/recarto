package graph

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/configsearch"
)

// SettingReferences returns textual evidence only. A matching test is
// neither an inferred call edge nor proof that the test passed. Rank
// candidate definitions using the index, then check their actual bytes.
func (e *Engine) SettingReferences(ctx context.Context, wt string, settings []configsearch.Match, tests, readers bool) ([]ContentMatch, error) {
	if len(settings) == 0 || !tests && !readers {
		return nil, nil
	}
	var text strings.Builder
	for _, m := range settings {
		text.WriteString(m.Key + " " + path.Base(m.Path) + " ")
	}
	q := textQuery{table: "nodes_fts_stem", match: orMatch(searchWords(text.String(), 24)), describe: true}
	hits, err := textHits(ctx, e.st.DB, wt, q, "", "", 128)
	if err != nil {
		return nil, err
	}
	var candidates []SearchResult
	for _, h := range hits {
		r := h.result
		if (r.IsTest() && !tests) || (!r.IsTest() && !readers) {
			continue
		}
		if isOperationKind(r.Kind) {
			candidates = append(candidates, r)
		}
		if len(candidates) == maxEvidenceDefinitions {
			break
		}
	}
	bodies, err := e.referenceBodies(ctx, wt, candidates)
	if err != nil {
		return nil, err
	}
	var out []ContentMatch
	for _, m := range settings {
		seenTest, seenReader := !tests, !readers
		for _, r := range candidates {
			if r.IsTest() && seenTest || !r.IsTest() && seenReader {
				continue
			}
			body, ok := bodies[r.Ref()]
			if !ok {
				continue
			}
			line, text := settingMention(m, body, r.IsTest())
			if line == 0 {
				continue
			}
			hit := ContentMatch{isTest: r.IsTest(), Path: r.Path, Symbol: r.QualifiedName, Kind: r.Kind, Line: line, Text: text}
			if !slices.Contains(out, hit) {
				out = append(out, hit)
			}
			if r.IsTest() {
				seenTest = true
			} else {
				seenReader = true
			}
		}
	}
	return out, ctx.Err()
}

// A symptom report can dilute the score of a reader. On a miss, keep
// only eligible operations that also contain the exact quoted key.
// The reference is evidence about the code, never a key declaration.
func (e *Engine) verifiedKeyReaders(ctx context.Context, wt string, q conceptQuery, ranked []*conceptHit) ([]*conceptHit, error) {
	if !q.question || !q.hints.unscoped(q.intent) || len(q.hints.Names) != 1 || !configsearch.IsKey(q.hints.Names[0]) {
		return nil, nil
	}
	key := configsearch.Match{Key: q.hints.Names[0]}
	var candidates []SearchResult
	for _, h := range ranked {
		if isOperationKind(h.result.Kind) && ValueTier(h.result) == 0 {
			candidates = append(candidates, h.result)
			if len(candidates) == maxEvidenceDefinitions {
				break
			}
		}
	}
	bodies, err := e.referenceBodies(ctx, wt, candidates)
	if err != nil {
		return nil, err
	}
	var out []*conceptHit
	for _, h := range ranked {
		if body, ok := bodies[h.result.Ref()]; ok {
			if line, _ := settingMention(key, body, false); line != 0 {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

func (e *Engine) referenceBodies(ctx context.Context, wt string, candidates []SearchResult) (map[string]SourceDefinition, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	var paths []string
	for _, r := range candidates {
		if !slices.Contains(paths, r.Path) {
			paths = append(paths, r.Path)
		}
	}
	listed, err := liveGitPaths(ctx, wt, paths...)
	if err != nil {
		return nil, err
	}
	if listed != nil {
		// Keep the caller's ranking intact while restricting reads.
		candidates = slices.DeleteFunc(slices.Clone(candidates), func(r SearchResult) bool { return !listed[r.Path] })
	}
	bodies, _, err := e.readEvidence(ctx, wt, candidates, MaxEvidenceBytes, verifiedText)
	return bodies, err
}

// An exact quoted key can be a reader even when its configuration file
// is never named. A test must also identify the file in the same body,
// since several deployments can set the same variable to different values.
func settingMention(m configsearch.Match, body SourceDefinition, test bool) (int, string) {
	if !strings.Contains(body.Text, m.Key) || !m.MentionedIn(body.Text) {
		return 0, ""
	}
	if !quoted(body.Text, m.Path) && (test || !strings.ContainsAny(m.Key, "_.-")) {
		return 0, ""
	}
	n := body.StartLine
	for line := range strings.Lines(body.Text) {
		text := strings.TrimSpace(line)
		if len(text) <= 320 && !strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "#") && !strings.HasPrefix(text, "*") &&
			(quoted(text, m.Key) || test && quotedAssignment(text, m.Key)) {
			return n, text
		}
		n++
	}
	return 0, ""
}

func quoted(text, key string) bool {
	for _, quote := range []string{"\"", "'", "`"} {
		if strings.Contains(text, quote+key+quote) {
			return true
		}
	}
	return false
}

func quotedAssignment(text, key string) bool {
	for _, quote := range []string{"\"", "'", "`"} {
		for _, prefix := range []string{"", "ARG ", "ENV "} {
			if strings.Contains(text, quote+prefix+key+"=") {
				return true
			}
		}
	}
	return false
}
