package memory

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

// ImportMemory is a portable memory record from a team snapshot.
type ImportMemory struct {
	ID                 string
	Kind               Kind
	Title              string
	Body               string
	Refs               []Ref
	Branch             string
	Author             string
	Source             string
	Confidence         float64
	ReinforcementCount int
	Pinned             bool
	CreatedAt          int64
	Extra              map[string]any
}

// ImportOutcome is the result of merging one snapshot record.
type ImportOutcome int

const (
	ImportSkipped    ImportOutcome = iota // id already present locally (idempotent re-import)
	ImportInserted                        // new memory, snapshot metadata preserved
	ImportReinforced                      // near-duplicate of an existing memory → reinforced
)

// ImportMemory merges one snapshot record. Replaying a known ID returns its
// local ID without changing the memory. A new ID with a near-duplicate body
// reinforces the existing memory so independently authored copies converge.
func (e *Engine) ImportMemory(ctx context.Context, im ImportMemory) (ImportOutcome, string, error) {
	var outcome ImportOutcome
	var id string
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		var err error
		outcome, id, err = e.mergeSnapshotRecord(ctx, c, im)
		if err != nil || outcome == ImportSkipped {
			return err
		}
		return ledger.IncrIn(ctx, c, "lifetime", "memories_recorded", 1)
	})
	if err != nil {
		return ImportSkipped, "", err
	}
	return outcome, id, nil
}

func (im ImportMemory) validate() error {
	if strings.TrimSpace(im.ID) == "" {
		return errors.New("memory: snapshot record requires an id")
	}
	if !im.Kind.Valid() {
		return errInvalidKind
	}
	for _, ref := range im.Refs {
		switch ref.Type {
		case RefTag, RefFile, RefSymbol:
		default:
			return errors.New("memory: unknown reference type in snapshot")
		}
	}
	return nil
}

// snapshotIdentity returns the existing ID if the record was already applied.
// A near-duplicate lives under its canonical ID. Replaying a snapshot after
// an unrelated edit must not reinforce that row again. If the canonical row
// has disappeared, a later re-authoring can legitimately recreate the ID.
func (e *Engine) snapshotIdentity(ctx context.Context, c store.Conn, im ImportMemory) (string, bool, error) {
	var id string
	err := c.QueryRowContext(ctx, `
		SELECT id FROM memories WHERE id=?
		UNION ALL
		SELECT m.id FROM memory_sync_merges s JOIN memories m ON m.id=s.canonical_id
		WHERE s.id=? AND s.updated_at>=?
		LIMIT 1`, im.ID, im.ID, im.CreatedAt).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	// Deleted rows have no MinHash bands. Check the original ID and any
	// canonical tombstone before a stale snapshot can resurrect the memory.
	covered, err := e.tombstoneCovers(ctx, c, im.ID, im.CreatedAt)
	return im.ID, covered, err
}

func (e *Engine) mergeSnapshotRecord(ctx context.Context, c store.Conn, im ImportMemory) (ImportOutcome, string, error) {
	if err := im.validate(); err != nil {
		return ImportSkipped, "", err
	}
	if id, seen, err := e.snapshotIdentity(ctx, c, im); err != nil || seen {
		return ImportSkipped, id, err
	}

	// Fingerprinting and search tokenization only matter for new identities.
	nm := NewMemory{
		Kind: im.Kind, Title: im.Title, Body: im.Body, Refs: im.Refs,
		Branch: im.Branch, Author: im.Author, Source: im.Source,
		Pinned: im.Pinned, Extra: im.Extra,
	}
	set := shingleSet(nm.Body)
	bands := bandHashes(minHashSignature(set))
	target, found, _, err := findNearDup(ctx, c, nm, bands, set, nil, true)
	if err != nil {
		return ImportSkipped, "", err
	}

	now := e.clk.Now().UnixMilli()
	if found {
		version, err := e.reinforceLocal(ctx, c, target, nm, now, clampConfidence(im.Confidence))
		if err != nil {
			return ImportSkipped, "", err
		}
		// A later HTTP tombstone for the original ID must reach this local row.
		if err := e.upsertSyncMerge(ctx, c, im.ID, target, im.CreatedAt); err != nil {
			return ImportSkipped, "", err
		}
		return ImportReinforced, target, e.markDirty(ctx, c, target, version)
	}

	// Preserve the original timestamp so a new checkout does not make old
	// memories look recent. A re-authored ID now owns its own row again.
	if err := e.insert(ctx, c, im.ID, nm, nm.searchText(), simHash64(set), bands, im.CreatedAt, nil); err != nil {
		return ImportSkipped, "", err
	}
	if err := e.clearSyncMerge(ctx, c, im.ID); err != nil {
		return ImportSkipped, "", err
	}
	if _, err := c.ExecContext(ctx,
		`UPDATE memories SET confidence=?, reinforcement_count=? WHERE id=?`,
		clampConfidence(im.Confidence), im.ReinforcementCount, im.ID); err != nil {
		return ImportSkipped, "", err
	}
	return ImportInserted, im.ID, e.markDirty(ctx, c, im.ID, now)
}

func clampConfidence(c float64) float64 {
	if c <= 0 {
		return 1.0 // missing/zero (or corrupt negative) → default full confidence
	}
	if c > 1.0 {
		return 1.0
	}
	return c
}
