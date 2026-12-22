package agents

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
)

func TestSessionDisplayCountsOnlyVisibleFieldsOnce(t *testing.T) {
	for _, budget := range []string{"576", "760", "2000"} {
		t.Run(budget, func(t *testing.T) {
			a := newWorkspaceTestApp(t, "main")
			t.Setenv("RECARTO_SESSION_BUDGET", budget)
			ctx := t.Context()
			const title = "Connection policy"
			const short = "Wait for the writer."
			const wsTitle = "Shared glossary"
			const wsBody = "Use product names consistently."
			rec := memory.NewMemory{Kind: memory.KindPreference, Title: title, Body: short + "\n" + strings.Repeat("details ", 100)}
			if _, _, _, err := a.Engine.Record(ctx, rec); err != nil {
				t.Fatal(err)
			}
			ws := memory.NewMemory{Kind: memory.KindPreference, Title: wsTitle, Body: wsBody}
			if _, _, _, err := a.Workspace.Engine.Record(ctx, ws); err != nil {
				t.Fatal(err)
			}

			event := Event{Kind: KindSessionStart, Agent: "claude-code", SessionID: "s1", Source: "startup"}
			got, err := Handle(ctx, a, event)
			if err != nil || !strings.Contains(got.Context, wsBody) || strings.Contains(got.Context, "details") {
				t.Fatalf("unexpected block %q, %v", got.Context, err)
			}
			event.Source = "resume"
			resume, err := Handle(ctx, a, event)
			if err != nil || resume.Context != "" {
				t.Fatalf("unexpected resume %q, %v", resume.Context, err)
			}

			check := func(l *ledger.Ledger, metric string, want int64) {
				t.Helper()
				if n, err := l.Get(ctx, "lifetime", metric); err != nil || n != want {
					t.Errorf("%s = %d, want %d, %v", metric, n, want, err)
				}
			}
			check(ledger.New(a.Workspace.Store), "recall_session_body", 1)
			check(ledger.New(a.Workspace.Store), "recall_tokens_injected", int64(ledger.EstimateTokens(wsTitle+" "+wsBody)))
			var n, tokens int64
			switch budget {
			case "576": // The map reserve takes the repository's entire share.
			case "760":
				n, tokens = 1, int64(ledger.EstimateTokens(title))
				check(a.Ledger, "recall_session_title", 1)
			case "2000":
				n, tokens = 1, int64(ledger.EstimateTokens(title+" "+short))
				check(a.Ledger, "recall_session_excerpt", 1)
			}
			if strings.Contains(got.Context, title) != (n != 0) || strings.Contains(got.Context, short) != (budget == "2000") {
				t.Errorf("unexpected representation %q", got.Context)
			}
			check(a.Ledger, "recall_tokens_injected", tokens)
			check(a.Ledger, "memories_recalled", n)
			var stamps int64
			if err := a.Store.DB.QueryRow(`SELECT sum(recall_count) FROM memories`).Scan(&stamps); err != nil || stamps != n {
				t.Errorf("%d display stamps, want %d: %v", stamps, n, err)
			}
		})
	}
}
