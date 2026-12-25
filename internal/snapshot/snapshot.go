// Package snapshot serializes active memories to a committable JSONL file
// (.recarto/memory.jsonl) and imports them back through the memory engine's
// dedup-aware ImportSnapshot. Local activity signals (last_used_epoch, recall_count,
// archived_epoch) and derived indexes (FTS/MinHash) are intentionally excluded:
// the former leak usage and churn, the latter are recomputed on import.
package snapshot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/fileio"
	"github.com/gerwim/recarto/internal/memory"
)

// line is the portable wire shape of one memory.
type line struct {
	ID                 string         `json:"id"`
	Kind               string         `json:"kind"`
	Title              string         `json:"title"`
	Body               string         `json:"body"`
	Refs               []refLine      `json:"refs,omitempty"`
	Branch             string         `json:"branch,omitempty"`
	Author             string         `json:"author,omitempty"`
	Source             string         `json:"source,omitempty"`
	Confidence         float64        `json:"confidence"`
	ReinforcementCount int            `json:"reinforcement_count"`
	Pinned             bool           `json:"pinned,omitempty"`
	CreatedAt          int64          `json:"created_at"`
	Extra              map[string]any `json:"extra,omitempty"`
	// Worktree, last_used_epoch, recall_count, and archived_epoch are
	// intentionally absent: they are local runtime/activity context, not
	// portable knowledge. FTS/MinHash rows are recomputed on import.
}

type refLine struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// Export writes all active memories (pinned included) as id-sorted JSONL and
// returns the count. Deterministic ordering keeps git diffs minimal.
func Export(ctx context.Context, eng *memory.Engine, w io.Writer) (int, error) {
	bw := bufio.NewWriter(w)
	n := 0
	err := eng.WalkActive(ctx, func(r *memory.Record) error {
		l := line{
			ID: r.ID, Kind: string(r.Kind), Title: r.Title, Body: r.Body,
			Branch: r.Branch, Author: r.Author, Source: r.Source,
			Confidence: r.Confidence, ReinforcementCount: r.ReinforcementCount,
			Pinned: r.Pinned, CreatedAt: r.CreatedAt, Extra: r.Extra,
		}
		for _, ref := range r.Refs {
			l.Refs = append(l.Refs, refLine{Type: string(ref.Type), Value: ref.Value})
		}
		if err := fileio.WriteJSONLine(bw, &l); err != nil {
			return fmt.Errorf("snapshot memory %s: %w", r.ID, err)
		}
		n++
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	return n, nil
}

// Import reads JSONL from the current position. It reports committed counts
// only. A seekable reader lets the store retry on transient write contention.
func Import(ctx context.Context, eng *memory.Engine, r io.Reader) (inserted, reinforced, skipped int, err error) {
	seeker, seekable := r.(io.Seeker)
	var start int64
	if seekable {
		start, err = seeker.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	started := false
	stats, err := eng.ImportSnapshot(ctx, "", func(accept func(memory.ImportMemory) error) error {
		if started {
			if !seekable {
				return errors.New("snapshot: cannot retry import on a non-seekable reader")
			}
			if _, err := seeker.Seek(start, io.SeekStart); err != nil {
				return err
			}
		}
		started = true
		return scan(ctx, r, accept)
	})
	return stats.Inserted, stats.Reinforced, stats.Skipped, err
}

func scan(ctx context.Context, r io.Reader, accept func(memory.ImportMemory) error) error {
	sc := fileio.JSONLines(r)
	n := 0
	for sc.Scan() {
		n++
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(sc.Bytes()) == 0 {
			continue
		}
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return fmt.Errorf("snapshot line %d: %w", n, err)
		}
		if err := accept(l.memory()); err != nil {
			return fmt.Errorf("snapshot line %d: %w", n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("snapshot line %d: %w", n+1, err)
	}
	return ctx.Err()
}

func (l line) memory() memory.ImportMemory {
	im := memory.ImportMemory{
		ID: l.ID, Kind: memory.Kind(l.Kind), Title: l.Title, Body: l.Body,
		Branch: l.Branch, Author: l.Author, Source: l.Source,
		Confidence: l.Confidence, ReinforcementCount: l.ReinforcementCount,
		Pinned: l.Pinned, CreatedAt: l.CreatedAt, Extra: l.Extra,
	}
	for _, ref := range l.Refs {
		im.Refs = append(im.Refs, memory.Ref{Type: memory.RefType(ref.Type), Value: ref.Value})
	}
	return im
}
