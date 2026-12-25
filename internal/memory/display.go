package memory

import (
	"context"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

// DisplayChannel distinguishes a requested memory lookup from a suggestion
// included as part of another operation. Neither is a verification.
type DisplayChannel string

const (
	LookupDisplay  DisplayChannel = "lookup"
	TaskDisplay    DisplayChannel = "task"
	SessionDisplay DisplayChannel = "session"
)

// DisplayField identifies the most detailed representation shown with the
// title. Channel and field are the only dimensions written to the ledger.
type DisplayField string

const (
	ShownTitle       DisplayField = "title"
	ShownExcerpt     DisplayField = "excerpt"
	ShownBody        DisplayField = "body"
	ShownCause       DisplayField = "cause"
	ShownFix         DisplayField = "fix"
	ShownCauseAndFix DisplayField = "cause_and_fix"
)

// Display carries no text. The ID is only used to stamp the local record.
type Display struct {
	ID     string
	field  DisplayField
	tokens int
}

func NewDisplay(id string, field DisplayField, title, body string) Display {
	n := len(title) + len(body)
	if body != "" {
		n++ // title/body separator, matching Record.estimatedTokens
	}
	return Display{ID: id, field: field, tokens: ledger.EstimateTokensBytes(n)}
}

func fullDisplays(rs []RecallResult) []Display {
	out := make([]Display, 0, len(rs))
	for _, r := range rs {
		out = append(out, NewDisplay(r.Record.ID, ShownBody, r.Record.Title, r.Record.Body))
	}
	return out
}

// NoteDisplayed commits a final page and its counters together. Never call
// this for intermediate candidates. Only explicit lookups refresh age, and
// even those leave repeatedly noisy records alone.
func (e *Engine) NoteDisplayed(ctx context.Context, channel DisplayChannel, page []Display) error {
	if len(page) == 0 {
		if channel == LookupDisplay {
			return e.led.Incr(ctx, "lifetime", "recall_misses", 1)
		}
		return nil
	}
	ids := make([]string, len(page))
	counts := map[string]int64{"memories_recalled": int64(len(page))}
	for i, d := range page {
		ids[i] = d.ID
		counts["recall_tokens_injected"] += int64(d.tokens)
		counts["recall_"+string(channel)+"_"+string(d.field)]++
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		refresh := channel == LookupDisplay
		var epoch int64
		if refresh {
			var err error
			epoch, err = getMetaInt(ctx, c, metaActivityEpoch, 1)
			if err != nil {
				return err
			}
		}
		if err := execIn(ctx, c, `UPDATE memories
     SET last_used_epoch=CASE WHEN ?=1 AND NOT (noise_count>=2 AND upvote_count=0)
                             THEN ? ELSE last_used_epoch END,
         recall_count=recall_count+1
     WHERE id IN (%s)`, ids, refresh, epoch); err != nil {
			return err
		}
		for metric, count := range counts {
			if err := ledger.IncrIn(ctx, c, "lifetime", metric, count); err != nil {
				return err
			}
		}
		return nil
	})
}
