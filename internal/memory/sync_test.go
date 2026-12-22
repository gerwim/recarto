package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// clearOutbox is a test-only convenience over the now version-guarded
// ClearPushed: it reads each id's current memory_sync_outbox version and
// clears exactly that version, mirroring what a real push does after a
// successful HTTP round trip. Tests that want to exercise the race guard
// itself build IDVersion values directly instead of using this helper.
func clearOutbox(t *testing.T, e *Engine, ctx context.Context, ids ...string) {
	t.Helper()
	var versions []IDVersion
	for _, id := range ids {
		var v int64
		if err := e.st.DB.QueryRowContext(ctx,
			`SELECT updated_at FROM memory_sync_outbox WHERE memory_id=?`, id).Scan(&v); err != nil {
			continue // not currently queued; nothing to clear
		}
		versions = append(versions, IDVersion{ID: id, Version: v})
	}
	if err := e.ClearPushed(ctx, versions); err != nil {
		t.Fatal(err)
	}
}

// markTombstonesPushed is the tombstone analogue of clearOutbox.
func markTombstonesPushed(t *testing.T, e *Engine, ctx context.Context, ids ...string) {
	t.Helper()
	var versions []IDVersion
	for _, id := range ids {
		var v int64
		if err := e.st.DB.QueryRowContext(ctx,
			`SELECT deleted_at FROM memory_tombstones WHERE id=?`, id).Scan(&v); err != nil {
			continue
		}
		versions = append(versions, IDVersion{ID: id, Version: v})
	}
	if err := e.MarkTombstonesPushed(ctx, versions); err != nil {
		t.Fatal(err)
	}
}

func TestSyncApplyInsertsNewRecord(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	rec := syncwire.Record{
		ID: "r1", Kind: string(KindLearning), Title: "t", Body: "a durable learning about retries",
		Confidence: 0.8, ReinforcementCount: 2, CreatedAt: 500, UpdatedAt: 700,
		Refs: []syncwire.Ref{{Type: "file", Value: "a.go"}},
	}
	out, id, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncInserted || id != "r1" {
		t.Fatalf("want inserted r1, got %v %s", out, id)
	}
	got, _ := e.GetByID(ctx, "r1")
	if got == nil {
		t.Fatal("record not found")
	}
	if got.CreatedAt != 500 || got.UpdatedAt != 700 {
		t.Fatalf("timestamps not preserved: %+v", got)
	}
	if got.Confidence != 0.8 || got.ReinforcementCount != 2 {
		t.Fatalf("metadata not preserved: %+v", got)
	}
	if len(got.Refs) != 1 || got.Refs[0].Value != "a.go" {
		t.Fatalf("refs not persisted: %+v", got.Refs)
	}

	// An inserted-via-sync row must NOT be queued for push (it came from
	// elsewhere — pushing it back would echo it straight to the server).
	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("SyncApply insert must not dirty the outbox, got %v", pending)
	}
}

func TestSyncApplyReinforcesNearDupAndReturnsCanonicalID(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	local, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "a durable learning about retries and backoff",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Clear the outbox entry Record() created, so the test cleanly observes only
	// what SyncApply itself does to the outbox below.
	clearOutbox(t, e, ctx, local)

	rec := syncwire.Record{
		ID: "remote-1", Kind: string(KindLearning), Title: "t",
		Body: "a durable learning about retries and backoff!", Confidence: 0.95, Pinned: true,
		CreatedAt: 2000, UpdatedAt: 2000,
	}
	out, id, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced {
		t.Fatalf("want reinforced, got %v", out)
	}
	if id != local {
		t.Fatalf("canonical id must be the existing local row %q, got %q", local, id)
	}
	got, _ := e.GetByID(ctx, local)
	if !got.Pinned || got.Confidence < 0.95 {
		t.Fatalf("reinforce must MAX pinned/confidence: %+v", got)
	}
	// remote-1 never exists as its own row.
	if r, _ := e.GetByID(ctx, "remote-1"); r != nil {
		t.Fatalf("a reinforced near-dup must not create a row at the incoming id")
	}
	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("SyncApply reinforce must not dirty the outbox, got %v", pending)
	}
}

// TestSyncApplyReinforceReplayIsIdempotent proves that re-applying the exact
// same wire record that previously reinforced a near-duplicate (a client
// retry after a push whose response was lost, or a replayed pull page) is a
// Noop, not a second reinforcement. A reinforce-merge never creates a row at
// the incoming id, so without memory_sync_merges remembering "this id, at
// this updated_at, already merged into canonical X", every replay looks
// identical to a fresh independent-authoring convergence and would reinforce
// the target again — inflating reinforcement_count and, on the server,
// bumping sync_index.seq again on every retry.
func TestSyncApplyReinforceReplayIsIdempotent(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	local, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "always retry idempotent operations on timeout",
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, local)

	rec := syncwire.Record{
		ID: "remote-1", Kind: string(KindLearning), Title: "t",
		Body: "always retry idempotent operations on timeout!", CreatedAt: 2000, UpdatedAt: 2000,
	}
	out, id, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced || id != local {
		t.Fatalf("setup: want reinforced %s, got %v %s", local, out, id)
	}
	afterFirst, _ := e.GetByID(ctx, local)
	if afterFirst.ReinforcementCount != before.ReinforcementCount+1 {
		t.Fatalf("setup: reinforce must bump the count once, got %+v", afterFirst)
	}

	// Replay the IDENTICAL record (same id, same updated_at) — simulates a
	// retried push/pull of a change the peer already applied.
	out, id, err = e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("a replayed reinforce-merge must be a Noop, got %v", out)
	}
	if id != local {
		t.Fatalf("a Noop replay must still report the canonical id %s, got %s", local, id)
	}
	afterReplay, _ := e.GetByID(ctx, local)
	if afterReplay.ReinforcementCount != afterFirst.ReinforcementCount {
		t.Fatalf("a replayed reinforce-merge must not bump reinforcement_count again: before=%d after=%d",
			afterFirst.ReinforcementCount, afterReplay.ReinforcementCount)
	}

	// A genuinely NEWER edit of the same origin row (later updated_at) must
	// still reinforce again — only an exact-or-older replay is a Noop.
	newer := rec
	newer.UpdatedAt = 3000
	out, id, err = e.SyncApply(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced || id != local {
		t.Fatalf("a newer edit of an already-merged id must reinforce again, got %v %s", out, id)
	}
	afterNewer, _ := e.GetByID(ctx, local)
	if afterNewer.ReinforcementCount != afterFirst.ReinforcementCount+1 {
		t.Fatalf("a newer edit must bump reinforcement_count again: got %+v", afterNewer)
	}
}

func TestSyncApplyLWWUpdateNewerWins(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindPreference, Title: "old", Body: "prefer tabs over spaces"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	rec := syncwire.Record{
		ID: id, Kind: string(KindPreference), Title: "new", Body: "prefer spaces over tabs, decided later",
		Confidence: 1.0, ReinforcementCount: 5, CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt + 1000,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated %s, got %v %s", id, out, canon)
	}
	after, _ := e.GetByID(ctx, id)
	if after.Title != "new" || after.Body != rec.Body {
		t.Fatalf("newer incoming record must overwrite content: %+v", after)
	}
	if after.UpdatedAt != before.UpdatedAt+1000 {
		t.Fatalf("updated_at must adopt the incoming (newer) value: %+v", after)
	}
	if after.ReinforcementCount != 5 {
		t.Fatalf("reinforcement_count must take the incoming MAX: %+v", after)
	}
}

// TestSyncApplyLWWUpdatePreservesUnionedRefsInSearchText proves a same-id
// newer-wins update reindexes search_text/FTS from the UNIONED ref set (local
// ∪ incoming), not merely the incoming record's refs. memory_refs itself is
// already unioned (INSERT OR IGNORE); before this fix, a newer remote update
// carrying fewer/different refs than the local row would still union the DB
// rows but silently drop the local-only ref from lexical recall, since
// search_text/FTS were rebuilt from rec.Refs alone.
func TestSyncApplyLWWUpdatePreservesUnionedRefsInSearchText(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "retry storage writes on conflict",
		Refs: []Ref{{Type: RefType("file"), Value: "storage/local_only_ref.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	rec := syncwire.Record{
		ID: id, Kind: string(KindLearning), Title: "t", Body: "retry storage writes on conflict, revised",
		Refs:      []syncwire.Ref{{Type: "file", Value: "storage/remote_only_ref.go"}},
		CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt + 1000,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated %s, got %v %s", id, out, canon)
	}
	after, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.SearchText, "local_only_ref") {
		t.Fatalf("search_text must still contain the pre-existing local ref after a newer sync update, got %q", after.SearchText)
	}
	if !strings.Contains(after.SearchText, "remote_only_ref") {
		t.Fatalf("search_text must contain the incoming ref, got %q", after.SearchText)
	}
	refValues := map[string]bool{}
	for _, r := range after.Refs {
		refValues[r.Value] = true
	}
	if !refValues["storage/local_only_ref.go"] || !refValues["storage/remote_only_ref.go"] {
		t.Fatalf("memory_refs must contain both refs (already unioned), got %+v", after.Refs)
	}
}

func TestSyncApplyLWWUpdatePersistsExtraMetadata(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	// A row that already exists locally (e.g. bootstrapped from an earlier
	// pull) with no extra metadata yet.
	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindFeedback, Title: "t", Body: "recarto ranked the wrong result first"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	// A newer incoming record — e.g. a resolved feedback report pushed from
	// another machine — carries kind-specific extra metadata (mirrors what
	// ResolveFeedback stores under extra.resolution_note).
	rec := syncwire.Record{
		ID: id, Kind: string(KindFeedback), Title: "t", Body: "recarto ranked the wrong result first",
		Status: "resolved", Extra: map[string]any{"resolution_note": "fixed in v2"},
		CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt + 1000,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated %s, got %v %s", id, out, canon)
	}
	after, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if note, _ := after.Extra["resolution_note"].(string); note != "fixed in v2" {
		t.Fatalf("a newer incoming record's extra metadata must be persisted, got %+v", after.Extra)
	}
}

func TestSyncApplyAbsentInsertPersistsExtraMetadata(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	// Bootstrap: this id has never existed locally, so SyncApply takes the
	// insert path — extra metadata must still survive (mirrors ImportMemory's
	// insert path, which already preserves it).
	rec := syncwire.Record{
		ID: "fb-1", Kind: string(KindFeedback), Title: "t", Body: "recarto ranked the wrong result first",
		Status: "resolved", Extra: map[string]any{"resolution_note": "fixed in v2"},
		CreatedAt: 500, UpdatedAt: 700,
	}
	out, id, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncInserted || id != "fb-1" {
		t.Fatalf("want inserted fb-1, got %v %s", out, id)
	}
	got, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if note, _ := got.Extra["resolution_note"].(string); note != "fixed in v2" {
		t.Fatalf("a bootstrap insert must preserve extra metadata, got %+v", got.Extra)
	}
}

func TestSyncApplyExistingOlderKeepsLocalButMaxesSoftSignals(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(5_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindPreference, Title: "keep me", Body: "prefer tabs over spaces"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	// Incoming record is OLDER (updated_at in the past) but claims higher
	// confidence/reinforcement/pinned — those must still ratchet up even though
	// content is not overwritten.
	rec := syncwire.Record{
		ID: id, Kind: string(KindPreference), Title: "should not appear", Body: "should not appear either",
		Confidence: 1.0, ReinforcementCount: before.ReinforcementCount + 10, Pinned: true,
		CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt - 1,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated (soft-signal merge) %s, got %v %s", id, out, canon)
	}
	after, _ := e.GetByID(ctx, id)
	if after.Title != before.Title || after.Body != before.Body {
		t.Fatalf("an older incoming record must not overwrite content: %+v", after)
	}
	if !after.Pinned {
		t.Fatalf("pinned must ratchet up even from a stale record: %+v", after)
	}
	if after.ReinforcementCount != before.ReinforcementCount+10 {
		t.Fatalf("reinforcement_count must still take MAX: %+v", after)
	}
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("updated_at must NOT change when content is not overwritten: %+v", after)
	}
}

// ftsCount reports how many memories_fts rows exist for id (0 or 1 — Index/
// Delete never leave duplicates).
func ftsCount(t *testing.T, e *Engine, id string) int {
	t.Helper()
	var n int
	if err := e.st.DB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE memory_id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSyncApplyLWWUpdateWithTerminalStatusDropsFromFTS proves a newer-wins
// same-id update that carries a terminal incoming status (done/resolved/
// superseded — e.g. a todo completed on another machine, pulled in here)
// removes the row from the lexical FTS index, exactly like the local
// completion paths (CompleteTodo/ResolveFeedback/an explicit supersede)
// already do. Before this fix, syncApplyExisting's newer-wins branch always
// re-indexed FTS regardless of status, so a remote completion pulled in here
// would keep crowding active memories out of lexical recall's ranked
// candidates even though recall's status filter would eventually exclude it.
func TestSyncApplyLWWUpdateWithTerminalStatusDropsFromFTS(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindTodo, Title: "t", Body: "ship the feature"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)
	if ftsCount(t, e, id) != 1 {
		t.Fatal("setup: an active todo must be FTS-indexed")
	}

	rec := syncwire.Record{
		ID: id, Kind: string(KindTodo), Title: "t", Body: "ship the feature",
		Status: "done", CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt + 1000,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated %s, got %v %s", id, out, canon)
	}
	after, _ := e.GetByID(ctx, id)
	if after.Status != "done" {
		t.Fatalf("status must adopt the incoming terminal status: %+v", after)
	}
	if ftsCount(t, e, id) != 0 {
		t.Fatal("a same-id sync update landing a terminal status must drop the row from memories_fts")
	}
}

// TestSyncApplyStaleRecordAddingRefRebuildsSearchTextAndFTS proves the
// keep-local-content branch (incoming record not newer than local) still
// rebuilds search_text/FTS when the incoming record contributes a NEW ref —
// memory_refs is unioned regardless of which side is newer, and before this
// fix only the newer-wins branch kept search_text/FTS in step with that
// union, leaving the index silently behind memory_refs whenever a stale/
// equal record was the one carrying a new ref.
func TestSyncApplyStaleRecordAddingRefRebuildsSearchTextAndFTS(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(5_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "retry storage writes on conflict",
		Refs: []Ref{{Type: RefType("file"), Value: "storage/local_only_ref.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	// Older (or equal) incoming record — content must NOT change — but it
	// carries a ref the local row doesn't have yet.
	rec := syncwire.Record{
		ID: id, Kind: string(KindLearning), Title: "should not appear", Body: "should not appear either",
		Refs:      []syncwire.Ref{{Type: "file", Value: "storage/stale_side_ref.go"}},
		CreatedAt: before.CreatedAt, UpdatedAt: before.UpdatedAt - 1,
	}
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncUpdated || canon != id {
		t.Fatalf("want updated (ref-only merge) %s, got %v %s", id, out, canon)
	}
	after, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != before.Title || after.Body != before.Body {
		t.Fatalf("a stale incoming record must not overwrite content: %+v", after)
	}
	if !strings.Contains(after.SearchText, "local_only_ref") || !strings.Contains(after.SearchText, "stale_side_ref") {
		t.Fatalf("search_text must be rebuilt from the unioned refs even on the stale-record path, got %q", after.SearchText)
	}
	if ftsCount(t, e, id) != 1 {
		t.Fatal("the row is still active, so it must remain FTS-indexed")
	}
	var ftsText string
	if err := e.st.DB.QueryRow(`SELECT search_text FROM memories_fts WHERE memory_id=?`, id).Scan(&ftsText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ftsText, "stale_side_ref") {
		t.Fatalf("FTS entry must reflect the newly unioned ref, got %q", ftsText)
	}
}

func TestSyncApplyIdempotentReapplyIsNoop(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	rec := syncwire.Record{
		ID: "r1", Kind: string(KindLearning), Title: "t", Body: "a durable learning about retries",
		Confidence: 0.8, ReinforcementCount: 2, CreatedAt: 500, UpdatedAt: 700,
	}
	if out, _, err := e.SyncApply(ctx, rec); err != nil || out != SyncInserted {
		t.Fatalf("setup insert: out=%v err=%v", out, err)
	}
	// Re-applying the exact same record (as a naive re-push/re-pull would) must
	// be a genuine no-op: no content changed, so the server must not bump seq
	// for it and the client outbox must stay empty.
	out, canon, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("idempotent re-apply must be a Noop, got %v (canon=%s)", out, canon)
	}
}

func TestSyncApplyTombstoneDeletesLocalRow(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "ephemeral note"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	out, canon, err := e.SyncApply(ctx, syncwire.Record{ID: id, Deleted: true, UpdatedAt: before.UpdatedAt + 1000})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncTombstoned || canon != id {
		t.Fatalf("want tombstoned %s, got %v %s", id, out, canon)
	}
	if rec, _ := e.GetByID(ctx, id); rec != nil {
		t.Fatalf("tombstone must delete the local row: %+v", rec)
	}
}

func TestSyncApplyTombstoneGuardsAgainstResurrection(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "ephemeral note about caches"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)
	deleteAt := before.UpdatedAt + 1000

	if out, _, err := e.SyncApply(ctx, syncwire.Record{ID: id, Deleted: true, UpdatedAt: deleteAt}); err != nil || out != SyncTombstoned {
		t.Fatalf("setup tombstone: out=%v err=%v", out, err)
	}

	// An older non-deleted record for the same id arrives after the tombstone
	// (e.g. a stale, out-of-order pull page) — it must NOT resurrect the row.
	stale := syncwire.Record{
		ID: id, Kind: string(KindLearning), Title: "t", Body: "ephemeral note about caches",
		CreatedAt: before.CreatedAt, UpdatedAt: deleteAt - 1,
	}
	out, _, err := e.SyncApply(ctx, stale)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("a record older than a recorded tombstone must be dropped as Noop, got %v", out)
	}
	if rec, _ := e.GetByID(ctx, id); rec != nil {
		t.Fatalf("resurrection guard failed: row reappeared: %+v", rec)
	}
}

func TestSyncApplyTombstoneOlderThanLocalEditKeepsLocal(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "still relevant note"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	// A tombstone that predates the local row's last edit must lose: the local
	// edit happened after the remote decided to delete it.
	out, _, err := e.SyncApply(ctx, syncwire.Record{ID: id, Deleted: true, UpdatedAt: before.UpdatedAt - 1})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("a stale tombstone must not win over a newer local edit, got %v", out)
	}
	if rec, _ := e.GetByID(ctx, id); rec == nil {
		t.Fatal("local row must survive a stale tombstone")
	}
}

// TestSyncApplyTombstoneResolvesNearDupMergeAlias covers the scenario a
// review pass flagged: a tombstone arriving for an id that was previously
// merged into a different canonical row (via syncApplyAbsent's near-dup
// reinforce path, which never creates a row at the incoming id) must delete
// and tombstone the CANONICAL row, not silently no-op against an id that was
// never a row on this store. This is reachable in practice whenever a peer
// (including the sync server itself) receives two independently-authored
// near-duplicates under different ids and merges the later-seen one into the
// earlier — a subsequent Forget of the original id, authored on the machine
// that owns it, must still take effect here.
func TestSyncApplyTombstoneResolvesNearDupMergeAlias(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	// This store's own canonical row (e.g. authored locally, or pulled first).
	canonID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "always jitter retry backoff to avoid thundering herds",
	})
	if err != nil {
		t.Fatal(err)
	}

	// A near-duplicate arrives under a DIFFERENT id ("origin-1" — this is the
	// id the AUTHORING machine considers its own canonical row for this
	// memory). It has no local match by id, but content-matches canonID, so it
	// reinforces canonID and is recorded as an alias in memory_sync_merges
	// rather than ever becoming its own row.
	dup := syncwire.Record{
		ID: "origin-1", Kind: string(KindLearning), Title: "t",
		Body: "always jitter retry backoff to avoid thundering herds!", CreatedAt: 500, UpdatedAt: 500,
	}
	out, mergedInto, err := e.SyncApply(ctx, dup)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced || mergedInto != canonID {
		t.Fatalf("setup: want reinforced into %s, got %v %s", canonID, out, mergedInto)
	}
	if got, _ := e.GetByID(ctx, "origin-1"); got != nil {
		t.Fatalf("setup: origin-1 must never become its own row: %+v", got)
	}

	canonAfterMerge, _ := e.GetByID(ctx, canonID)

	// The authoring machine later Forgets its own row (id "origin-1") and that
	// tombstone reaches this store via sync (pull, or the server applying a
	// push) — it must resolve through the alias and delete the CANONICAL row.
	// The delete's clock must be newer than the reinforce's own updated_at
	// bump above, or it is (correctly) treated as a stale tombstone losing to
	// a later local edit — not the scenario under test here.
	deleteAt := canonAfterMerge.UpdatedAt + 1000
	out, target, err := e.SyncApply(ctx, syncwire.Record{ID: "origin-1", Deleted: true, UpdatedAt: deleteAt})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncTombstoned {
		t.Fatalf("want tombstoned, got %v", out)
	}
	if target != canonID {
		t.Fatalf("tombstone must resolve to the canonical id %s, got %s", canonID, target)
	}
	if got, _ := e.GetByID(ctx, canonID); got != nil {
		t.Fatalf("the canonical row must be deleted, but survived: %+v", got)
	}

	tombAt, hasTomb, err := e.getTombstone(ctx, e.st.DB, canonID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasTomb || tombAt != deleteAt {
		t.Fatalf("the tombstone must be recorded at the CANONICAL id, got hasTomb=%v at=%d", hasTomb, tombAt)
	}

	// A later independent push of the same near-duplicate content, still under
	// the original id, must not resurrect the canonical row: the replay guard
	// in syncApplyAbsent (memory_sync_merges, checked before any tombstone
	// lookup) already Noops an at-or-before-merge-time replay of "origin-1"
	// regardless of the delete.
	out, _, err = e.SyncApply(ctx, dup)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("a replay of the original near-dup push must not resurrect the deleted canonical row, got %v", out)
	}
	if got, _ := e.GetByID(ctx, canonID); got != nil {
		t.Fatalf("canonical row must stay deleted after a replayed near-dup push: %+v", got)
	}
}

// TestSyncApplyNonDeletedAliasRecordDoesNotResurrectAfterCanonicalTombstone
// covers a gap a review pass found in TestSyncApplyTombstoneResolvesNearDupMergeAlias's
// fix: that test only replayed the EXACT same (id, updated_at) near-duplicate
// record after the delete, which syncApplyAbsent's own memory_sync_merges
// replay guard already Noops regardless of any tombstone (it compares
// against the merge time, not the delete time). The gap is a DIFFERENT
// non-deleted record for the same alias id, with an updated_at strictly
// BETWEEN the merge time and the delete time: the replay guard lets it
// through (rec.UpdatedAt > mergedAt), but until the alias is resolved to the
// canonical id BEFORE the tombstone check, the tombstone lookup on the raw
// alias id finds nothing (the alias never has its own tombstone — the
// canonical id does), so the record falls through to syncApplyAbsent, finds
// no surviving near-duplicate (the canonical row is gone), and inserts a
// fresh row — resurrecting the memory under the alias id.
func TestSyncApplyNonDeletedAliasRecordDoesNotResurrectAfterCanonicalTombstone(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	canonID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "always cap goroutine pool size under load",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Merge alias "origin-2" -> canonID at updated_at=500.
	dup := syncwire.Record{
		ID: "origin-2", Kind: string(KindLearning), Title: "t",
		Body: "always cap goroutine pool size under load!", CreatedAt: 500, UpdatedAt: 500,
	}
	out, mergedInto, err := e.SyncApply(ctx, dup)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced || mergedInto != canonID {
		t.Fatalf("setup: want reinforced into %s, got %v %s", canonID, out, mergedInto)
	}

	canonAfterMerge, _ := e.GetByID(ctx, canonID)
	deleteAt := canonAfterMerge.UpdatedAt + 1000
	out, target, err := e.SyncApply(ctx, syncwire.Record{ID: "origin-2", Deleted: true, UpdatedAt: deleteAt})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncTombstoned || target != canonID {
		t.Fatalf("setup: want tombstoned %s, got %v %s", canonID, out, target)
	}
	if got, _ := e.GetByID(ctx, canonID); got != nil {
		t.Fatalf("setup: canonical row must be deleted: %+v", got)
	}

	// A delayed, non-deleted record for the alias id "origin-2" arrives with an
	// updated_at strictly between the merge (500) and the delete (deleteAt) —
	// newer than the merge, so the replay guard alone does not stop it; older
	// than the delete, so it must be dropped as a resurrection attempt via the
	// canonical tombstone, exactly like an ordinary same-id stale record would be.
	delayed := syncwire.Record{
		ID: "origin-2", Kind: string(KindLearning), Title: "t",
		Body: "always cap goroutine pool size under load!", CreatedAt: 500, UpdatedAt: deleteAt - 1,
	}
	out, _, err = e.SyncApply(ctx, delayed)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncNoop {
		t.Fatalf("a non-deleted alias record older than the canonical tombstone must be dropped as Noop, got %v", out)
	}
	if got, _ := e.GetByID(ctx, canonID); got != nil {
		t.Fatalf("canonical row must stay deleted, but a resurrection occurred: %+v", got)
	}
	if got, _ := e.GetByID(ctx, "origin-2"); got != nil {
		t.Fatalf("the alias id must not become its own resurrected row either: %+v", got)
	}

	// A genuinely newer record (after the delete) legitimately resurrects, same
	// as the ordinary same-id tombstone-vs-newer-record rule.
	newer := delayed
	newer.UpdatedAt = deleteAt + 1000
	out, id, err := e.SyncApply(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncInserted || id != "origin-2" {
		t.Fatalf("a record newer than the tombstone must legitimately re-insert, got %v %s", out, id)
	}
}

// TestSyncApplyStaleMergeAliasDoesNotMisdirectTombstoneAfterResurrection
// covers a gap a review pass found in the legitimate-reinsertion path
// TestSyncApplyNonDeletedAliasRecordDoesNotResurrectAfterCanonicalTombstone
// exercises only up to the reinsert itself: once alias "origin-3" legitimately
// reinserts as its OWN row after its old canonical merge target was deleted,
// the STALE memory_sync_merges("origin-3" -> old canonical) row must not
// survive that reinsertion. Before this fix it did, so a LATER tombstone for
// "origin-3" (deleting the newly resurrected row) resolved through the stale
// alias to the old, already-deleted canonical id instead — re-tombstoning a
// row that no longer exists while leaving the actually-live resurrected row
// under "origin-3" undeletable forever, and (on the sync server) indexing the
// delete under the wrong id entirely.
func TestSyncApplyStaleMergeAliasDoesNotMisdirectTombstoneAfterResurrection(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	canonID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "t", Body: "always cap goroutine pool size under load",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Merge alias "origin-3" -> canonID at updated_at=500.
	dup := syncwire.Record{
		ID: "origin-3", Kind: string(KindLearning), Title: "t",
		Body: "always cap goroutine pool size under load!", CreatedAt: 500, UpdatedAt: 500,
	}
	out, mergedInto, err := e.SyncApply(ctx, dup)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncReinforced || mergedInto != canonID {
		t.Fatalf("setup: want reinforced into %s, got %v %s", canonID, out, mergedInto)
	}

	// Delete the canonical row via a tombstone for the alias (resolves through
	// memory_sync_merges, as TestSyncApplyTombstoneResolvesNearDupMergeAlias
	// already proves).
	canonAfterMerge, _ := e.GetByID(ctx, canonID)
	deleteAt := canonAfterMerge.UpdatedAt + 1000
	out, target, err := e.SyncApply(ctx, syncwire.Record{ID: "origin-3", Deleted: true, UpdatedAt: deleteAt})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncTombstoned || target != canonID {
		t.Fatalf("setup: want tombstoned %s, got %v %s", canonID, out, target)
	}

	// A genuinely newer, non-deleted record for "origin-3" legitimately
	// resurrects it as its OWN row (the canonical row is gone, so there is no
	// surviving near-duplicate to reinforce).
	resurrectAt := deleteAt + 1000
	resurrected := syncwire.Record{
		ID: "origin-3", Kind: string(KindLearning), Title: "t",
		Body: "always cap goroutine pool size under load, reborn", CreatedAt: resurrectAt, UpdatedAt: resurrectAt,
	}
	out, id, err := e.SyncApply(ctx, resurrected)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncInserted || id != "origin-3" {
		t.Fatalf("setup: want a legitimate reinsert at origin-3, got %v %s", out, id)
	}
	if got, _ := e.GetByID(ctx, "origin-3"); got == nil {
		t.Fatal("setup: the resurrected row must exist at origin-3")
	}

	// A later forget of the resurrected row arrives as a tombstone for
	// "origin-3" — it must delete THAT row, not silently redirect through the
	// stale (pre-resurrection) alias to the long-gone canonical id.
	forgetAt := resurrectAt + 1000
	out, target, err = e.SyncApply(ctx, syncwire.Record{ID: "origin-3", Deleted: true, UpdatedAt: forgetAt})
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncTombstoned {
		t.Fatalf("want tombstoned, got %v", out)
	}
	if target != "origin-3" {
		t.Fatalf("a stale alias must not misdirect the tombstone: want target=origin-3, got %s", target)
	}
	if got, _ := e.GetByID(ctx, "origin-3"); got != nil {
		t.Fatalf("the resurrected row must be deleted, but survived: %+v", got)
	}
}

func TestSyncApplyTombstoneNotPushedBack(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "ephemeral note"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.GetByID(ctx, id)

	// Simulate learning about this delete via a PULL from the server (not a
	// local Forget): the resulting local tombstone must be marked as already
	// known remotely, so it never gets queued for an outbound push.
	if out, _, err := e.SyncApply(ctx, syncwire.Record{ID: id, Deleted: true, UpdatedAt: before.UpdatedAt + 1}); err != nil || out != SyncTombstoned {
		t.Fatalf("setup: out=%v err=%v", out, err)
	}
	pending, err := e.PendingTombstones(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID == id {
			t.Fatalf("a remote-learned tombstone must not be queued for push: %+v", p)
		}
	}
}

func TestForgetTombstoneIsQueuedForPush(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "forget me"})
	if err != nil {
		t.Fatal(err)
	}
	clearOutbox(t, e, ctx, id)
	if ok, err := e.Forget(ctx, id, "test"); err != nil || !ok {
		t.Fatalf("Forget: ok=%v err=%v", ok, err)
	}
	pending, err := e.PendingTombstones(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pending {
		if p.ID == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("an explicit Forget must queue a tombstone for push, got %+v", pending)
	}

	markTombstonesPushed(t, e, ctx, id)
	pending, err = e.PendingTombstones(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID == id {
			t.Fatalf("MarkTombstonesPushed must clear the pending queue: %+v", pending)
		}
	}
}

func TestCompactionNeverWritesTombstones(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	// Two near-duplicate active learnings: dedupSweep should merge (supersede)
	// one into the other without ever touching memory_tombstones.
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "always vendor go modules for reproducible builds"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "always vendor go modules for reproducible builds!"}); err != nil {
		t.Fatal(err)
	}
	if _, err := sweepTest(ctx, e); err != nil {
		t.Fatal(err)
	}
	// Also exercise archive/GC paths directly.
	if _, err := gcSupersededTest(ctx, e, false); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := evictTest(ctx, e, 1, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := gcArchivedTest(ctx, e, 1000); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_tombstones`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("compaction must never write tombstones (only explicit Forget does), found %d", n)
	}
}

func TestPendingPushClearedAfterPush(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "locally authored knowledge"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Record.ID != id {
		t.Fatalf("locally-authored Record must be queued for push, got %+v", pending)
	}
	clearOutbox(t, e, ctx, id)
	pending, err = e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("ClearPushed must empty the outbox, got %+v", pending)
	}
}

func TestCompleteTodoQueuesForPushWithDoneStatus(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindTodo, Title: "t", Body: "ship the feature"})
	if err != nil {
		t.Fatal(err)
	}
	clearOutbox(t, e, ctx, id)

	if ok, err := e.CompleteTodo(ctx, id); err != nil || !ok {
		t.Fatalf("CompleteTodo: ok=%v err=%v", ok, err)
	}

	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Record.ID != id {
		t.Fatalf("completing a todo must queue it for push, got %+v", pending)
	}
	if pending[0].Record.Status != "done" {
		t.Fatalf("pushed record must carry the done status, got %+v", pending[0])
	}
}

func TestResolveFeedbackQueuesForPush(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindFeedback, Title: "t", Body: "recarto ranked the wrong result first"})
	if err != nil {
		t.Fatal(err)
	}
	clearOutbox(t, e, ctx, id)

	if ok, err := e.ResolveFeedback(ctx, id, "fixed in v2"); err != nil || !ok {
		t.Fatalf("ResolveFeedback: ok=%v err=%v", ok, err)
	}

	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Record.ID != id || pending[0].Record.Status != "resolved" {
		t.Fatalf("resolving feedback must queue it for push as resolved, got %+v", pending)
	}
}

func TestSupersedeQueuesOldMemoryForPush(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	oldID, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Title: "t", Body: "use sqlite directly"})
	if err != nil {
		t.Fatal(err)
	}
	clearOutbox(t, e, ctx, oldID)

	newID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "t2", Body: "use a query builder instead", SupersedesID: oldID,
	})
	if err != nil {
		t.Fatal(err)
	}

	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]syncwire.Record{}
	for _, p := range pending {
		byID[p.Record.ID] = p.Record
	}
	if _, ok := byID[newID]; !ok {
		t.Fatalf("the new superseding record must be queued for push, got %+v", pending)
	}
	old, ok := byID[oldID]
	if !ok {
		t.Fatalf("an explicitly superseded record must also be queued for push (other machines must stop treating it as active), got %+v", pending)
	}
	if old.Status != "superseded" || old.SupersededBy != newID {
		t.Fatalf("superseded record's wire status must reflect the supersede, got %+v", old)
	}
}

func TestSyncApplyBootstrapInsertLandsNonActiveStatus(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	// Simulates a fresh machine bootstrapping (pulling for the very first time)
	// a todo that was already completed on the origin machine before this one
	// ever saw it: the id has never existed locally, so SyncApply takes the
	// insert path — it must not resurrect the todo as active.
	rec := syncwire.Record{
		ID: "todo-done-1", Kind: string(KindTodo), Title: "t", Body: "ship the feature",
		Status: "done", CreatedAt: 500, UpdatedAt: 700,
	}
	out, id, err := e.SyncApply(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out != SyncInserted || id != "todo-done-1" {
		t.Fatalf("want inserted todo-done-1, got %v %s", out, id)
	}
	got, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "done" {
		t.Fatalf("bootstrap insert must preserve the incoming non-active status, got %+v", got)
	}
	active, err := e.ActiveTodos(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range active {
		if a.ID == id {
			t.Fatalf("a bootstrapped done todo must not surface as an active todo: %+v", a)
		}
	}
}

func TestSyncApplyTxRollsBackWithCaller(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	rec := syncwire.Record{
		ID: "r1", Kind: string(KindLearning), Title: "t", Body: "a durable learning about retries",
		CreatedAt: 500, UpdatedAt: 700,
	}
	indexErr := errors.New("simulated index-bump failure")
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		outcome, id, err := e.SyncApplyTx(ctx, c, rec)
		if err != nil {
			return err
		}
		if id != rec.ID || outcome != SyncInserted {
			t.Errorf("apply returned %q, %v", id, outcome)
		}
		return indexErr
	})
	if !errors.Is(err, indexErr) {
		t.Fatalf("write failed: %v", err)
	}
	if got, err := e.GetByID(ctx, rec.ID); err != nil || got != nil {
		t.Fatalf("merge visible after rollback: %+v, %v", got, err)
	}
}

// TestClearPushedDoesNotDropNewerDirtyRow proves the ClearPushed race guard: a
// long-lived `recarto serve` process can have PendingPush read id X's outbox
// row (snapshotting it for an HTTP push), then — while that push is still in
// flight over the network — a completely separate write (another
// Record/CompleteTodo/ResolveFeedback/supersede call) lands on the SAME id
// and re-dirties it at a newer version. If ClearPushed matched on id alone,
// the push response arriving afterward would delete the outbox row entirely,
// silently dropping the newer, never-actually-sent change. Matching
// "id AND updated_at <= the version that was sent" makes that clear a no-op.
func TestClearPushedDoesNotDropNewerDirtyRow(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "will be re-dirtied mid-push"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Record.ID != id {
		t.Fatalf("setup: want one pending record for %s, got %+v", id, pending)
	}
	sentVersion := pending[0].Version

	// Simulate a write landing on the same id while the push above is still in
	// flight (e.g. another tool call in a long-lived MCP session) — it
	// re-dirties the outbox at a NEWER version, exactly like markDirty would.
	newerVersion := sentVersion + 1000
	if _, err := e.st.DB.ExecContext(ctx,
		`UPDATE memory_sync_outbox SET updated_at=? WHERE memory_id=?`, newerVersion, id); err != nil {
		t.Fatal(err)
	}

	// The in-flight push's response now arrives and tries to clear the OLD
	// version it actually sent — this must be a no-op against the newer row.
	if err := e.ClearPushed(ctx, []IDVersion{{ID: id, Version: sentVersion}}); err != nil {
		t.Fatal(err)
	}

	pending, err = e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Record.ID != id {
		t.Fatalf("a write that raced an in-flight push must remain queued, got %+v", pending)
	}
	if pending[0].Version != newerVersion {
		t.Fatalf("the outbox version must still reflect the newer write, got %d want %d", pending[0].Version, newerVersion)
	}
}

// TestPendingPushVersionIsAtomicWithContent pins the property
// TestClearPushedDoesNotDropNewerDirtyRow's race guard depends on but never
// itself exercised: that a PendingPushItem's Version and Record come from the
// SAME read (pendingPushSQL joins memories to memory_sync_outbox in one
// query), never a stale/newer mismatch from two separate reads. A prior
// implementation read the memory row (and its refs) in one query, then the
// outbox version in a second, separate query — a write landing on the same
// id between those two reads could pair OLD content with a NEWER version (or
// vice versa); pairing old content with a newer version is the dangerous
// direction, since ClearPushed would then believe that newer version's
// content had actually been sent and pushed, when it never was. This test
// asserts PendingPush's returned Version and Record.Body always match
// whatever is currently in the DB together, for several distinct writes to
// the same id, guarding against a regression back to the two-query form.
func TestPendingPushVersionIsAtomicWithContent(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "version one"})
	if err != nil {
		t.Fatal(err)
	}

	for _, body := range []string{"version two", "version three", "version four"} {
		if _, err := e.st.DB.ExecContext(ctx,
			`UPDATE memories SET body=?, updated_at=updated_at+1 WHERE id=?`, body, id); err != nil {
			t.Fatal(err)
		}
		newVersion := int64(0)
		if err := e.st.DB.QueryRowContext(ctx,
			`SELECT updated_at FROM memory_sync_outbox WHERE memory_id=?`, id).Scan(&newVersion); err != nil {
			t.Fatal(err)
		}
		newVersion++
		if _, err := e.st.DB.ExecContext(ctx,
			`UPDATE memory_sync_outbox SET updated_at=? WHERE memory_id=?`, newVersion, id); err != nil {
			t.Fatal(err)
		}

		pending, err := e.PendingPush(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 {
			t.Fatalf("want exactly one pending item for %s, got %+v", id, pending)
		}
		if pending[0].Record.Body != body {
			t.Fatalf("content mismatch: got %q want %q", pending[0].Record.Body, body)
		}
		if pending[0].Version != newVersion {
			t.Fatalf("version mismatch: got %d want %d (must be read from the SAME row as the content)",
				pending[0].Version, newVersion)
		}
	}
}

// TestMarkTombstonesPushedDoesNotDropNewerTombstoneVersion is the tombstone
// analogue of TestClearPushedDoesNotDropNewerDirtyRow: MarkTombstonesPushed
// must not flip pushed=1 for a version older than what memory_tombstones
// currently records, or a tombstone that was re-recorded at a newer
// deleted_at after being snapshotted for push (e.g. a concurrent remote
// delete for the same id learned mid-flight) would be marked as already
// pushed without that newer version ever actually reaching the server.
func TestMarkTombstonesPushedDoesNotDropNewerTombstoneVersion(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "forget me mid-flight"})
	if err != nil {
		t.Fatal(err)
	}
	clearOutbox(t, e, ctx, id)

	if ok, err := e.Forget(ctx, id, "test"); err != nil || !ok {
		t.Fatalf("Forget: ok=%v err=%v", ok, err)
	}
	pendingTombs, err := e.PendingTombstones(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sentVersion int64
	found := false
	for _, p := range pendingTombs {
		if p.ID == id {
			sentVersion, found = p.UpdatedAt, true
		}
	}
	if !found {
		t.Fatalf("setup: expected a pending tombstone for %s, got %+v", id, pendingTombs)
	}

	// Simulate the tombstone being re-recorded at a NEWER deleted_at while the
	// push above is still in flight.
	newerVersion := sentVersion + 1000
	if _, err := e.st.DB.ExecContext(ctx,
		`UPDATE memory_tombstones SET deleted_at=? WHERE id=?`, newerVersion, id); err != nil {
		t.Fatal(err)
	}

	// The in-flight push's response arrives and tries to confirm the OLD
	// version it actually sent — this must be a no-op against the newer row.
	if err := e.MarkTombstonesPushed(ctx, []IDVersion{{ID: id, Version: sentVersion}}); err != nil {
		t.Fatal(err)
	}

	pendingTombs, err = e.PendingTombstones(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, p := range pendingTombs {
		if p.ID == id {
			found = true
			if p.UpdatedAt != newerVersion {
				t.Fatalf("want the tombstone still queued at the newer version %d, got %d", newerVersion, p.UpdatedAt)
			}
		}
	}
	if !found {
		t.Fatalf("a tombstone version newer than what was confirmed pushed must remain queued, got %+v", pendingTombs)
	}
}

func TestSyncCRDTVerdictChangesAndHealConvergence(t *testing.T) {
	ctx := context.Background()
	clkA := clock.NewFake(time.UnixMilli(1_000_000))
	clkB := clock.NewFake(time.UnixMilli(1_000_000))
	srvClk := clock.NewFake(time.UnixMilli(1_000_000))
	clientA := newTestEngine(t, clkA)
	clientB := newTestEngine(t, clkB)
	server := newTestEngine(t, srvClk)
	fresh := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))

	id, _, _, err := clientA.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "sync crdt", Body: "unique sync crdt convergence body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientA.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictNoisy}); err != nil {
		t.Fatal(err)
	}
	pending, _ := clientA.PendingPush(ctx)
	staleNoisy := pending[0].Record
	if out, _, err := server.SyncApply(ctx, staleNoisy); err != nil || out != SyncInserted {
		t.Fatalf("initial insert: out=%v err=%v", out, err)
	}

	// Client A changes s1 from noisy -> verified (same updated_at on memory!).
	clkA.Advance(time.Second)
	if _, err := clientA.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	pending, _ = clientA.PendingPush(ctx)
	if out, _, err := server.SyncApply(ctx, pending[0].Record); err != nil || out != SyncUpdated {
		t.Fatalf("verdict change with older/equal updated_at must return SyncUpdated: out=%v err=%v", out, err)
	}

	// Stale push from older peer carrying old noisy vote is a SyncNoop.
	if out, _, err := server.SyncApply(ctx, staleNoisy); err != nil || out != SyncNoop {
		t.Fatalf("stale noisy push: out=%v err=%v, want SyncNoop", out, err)
	}

	// Repeated sync of current record is SyncNoop.
	if out, _, err := server.SyncApply(ctx, pending[0].Record); err != nil || out != SyncNoop {
		t.Fatalf("repeat push: out=%v err=%v, want SyncNoop", out, err)
	}

	srvRec, _ := server.GetByID(ctx, id)
	if srvRec.NoiseCount != 0 || srvRec.UpvoteCount != 1 {
		t.Fatalf("server counts = noise:%d up:%d, want 0/1", srvRec.NoiseCount, srvRec.UpvoteCount)
	}

	// Fresh store pull receives converged state.
	if out, _, err := fresh.SyncApply(ctx, ToWireRecord(srvRec)); err != nil || out != SyncInserted {
		t.Fatalf("fresh pull: out=%v err=%v", out, err)
	}
	freshRec, _ := fresh.GetByID(ctx, id)
	if freshRec.NoiseCount != 0 || freshRec.UpvoteCount != 1 {
		t.Fatalf("fresh counts = noise:%d up:%d, want 0/1", freshRec.NoiseCount, freshRec.UpvoteCount)
	}

	// Client B submits an older pre-verification dispute; server must NOT resurrect active dispute.
	if _, _, err := clientB.SyncApply(ctx, staleNoisy); err != nil {
		t.Fatal(err)
	}
	// Fake clock on clientB is at 1_000_000 (before s1's verified at 1_001_000).
	if _, err := clientB.Rate(ctx, RateInput{ID: id, SessionID: "s-old", Verdict: VerdictOutdated, Reason: "pre-verify"}); err != nil {
		t.Fatal(err)
	}
	pendingB, _ := clientB.PendingPush(ctx)
	if _, _, err := server.SyncApply(ctx, pendingB[0].Record); err != nil {
		t.Fatal(err)
	}
	srvRec, _ = server.GetByID(ctx, id)
	if srvRec.ActiveDisputeCount != 0 {
		t.Fatalf("pre-verification dispute resurrected active dispute: %+v", srvRec)
	}
}

func TestSyncCRDTLosslessConcurrentCountingAtScale(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	server := newTestEngine(t, clk)
	clientA := newTestEngine(t, clk)
	clientB := newTestEngine(t, clk)
	fresh := newTestEngine(t, clk)

	id, _, _, err := server.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "scale", Body: "lossless concurrent vote counting body",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 32; i++ {
		if _, err := server.Rate(ctx, RateInput{
			ID: id, SessionID: fmt.Sprintf("init-%02d", i), Verdict: VerdictVerified,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srvRec, _ := server.GetByID(ctx, id)
	wireBase := ToWireRecord(srvRec)
	if _, _, err := clientA.SyncApply(ctx, wireBase); err != nil {
		t.Fatal(err)
	}
	if _, _, err := clientB.SyncApply(ctx, wireBase); err != nil {
		t.Fatal(err)
	}

	if _, err := clientA.Rate(ctx, RateInput{ID: id, SessionID: "vm-a", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.Rate(ctx, RateInput{ID: id, SessionID: "vm-b", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}

	pA, _ := clientA.PendingPush(ctx)
	pB, _ := clientB.PendingPush(ctx)
	if _, _, err := server.SyncApply(ctx, pA[0].Record); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.SyncApply(ctx, pB[0].Record); err != nil {
		t.Fatal(err)
	}
	srvRec, _ = server.GetByID(ctx, id)
	if srvRec.UpvoteCount != 34 {
		t.Fatalf("server UpvoteCount = %d, want 34", srvRec.UpvoteCount)
	}
	if _, _, err := fresh.SyncApply(ctx, ToWireRecord(srvRec)); err != nil {
		t.Fatal(err)
	}
	freshRec, _ := fresh.GetByID(ctx, id)
	if freshRec.UpvoteCount != 34 {
		t.Fatalf("fresh UpvoteCount = %d, want 34", freshRec.UpvoteCount)
	}
}

func TestSyncCRDTOrderIndependentReplacementAndAlias(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	origin := newTestEngine(t, clk)
	peer1 := newTestEngine(t, clk)
	peer2 := newTestEngine(t, clk)

	origBody := "always pass timeout flag when running integration tests in ci pipeline"
	origID, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "ci timeout", Body: origBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := origin.Rate(ctx, RateInput{ID: origID, SessionID: "s-up", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	repRes, err := origin.Rate(ctx, RateInput{
		ID:        origID,
		SessionID: "s1",
		Verdict:   VerdictOutdated,
		Reason:    "local pipeline",
		Replacement: &RateReplacement{
			Body:  "always pass timeout flag when running integration tests in local pipeline",
			Title: "local timeout",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	repID := repRes.ReplacementID

	pending, _ := origin.PendingPush(ctx)
	byID := map[string]syncwire.Record{}
	for _, p := range pending {
		byID[p.Record.ID] = p.Record
	}

	// Order 1: B arrives before A_superseded.
	if out, id, err := peer1.SyncApply(ctx, byID[repID]); err != nil || out != SyncInserted || id != repID {
		t.Fatalf("peer1 B first: out=%v id=%s err=%v", out, id, err)
	}
	if out, id, err := peer1.SyncApply(ctx, byID[origID]); err != nil || out != SyncInserted || id != origID {
		t.Fatalf("peer1 A second: out=%v id=%s err=%v", out, id, err)
	}

	// Order 2: A_superseded arrives before B.
	if out, id, err := peer2.SyncApply(ctx, byID[origID]); err != nil || out != SyncInserted || id != origID {
		t.Fatalf("peer2 A first: out=%v id=%s err=%v", out, id, err)
	}
	if out, id, err := peer2.SyncApply(ctx, byID[repID]); err != nil || out != SyncInserted || id != repID {
		t.Fatalf("peer2 B second: out=%v id=%s err=%v", out, id, err)
	}

	for i, p := range []*Engine{peer1, peer2} {
		aRec, _ := p.GetByID(ctx, origID)
		bRec, _ := p.GetByID(ctx, repID)
		if aRec.Status != "superseded" || aRec.UpvoteCount != 1 {
			t.Fatalf("peer%d A = %+v", i+1, aRec)
		}
		if bRec.Status != "active" || bRec.UpvoteCount != 0 || bRec.SupersedesID != origID {
			t.Fatalf("peer%d B = %+v", i+1, bRec)
		}
	}
}

func TestSyncWireOmitsLocalFieldsAnd1100Compat(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "wire", Body: "check wire fields",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	pending, _ := e.PendingPush(ctx)
	b, err := json.Marshal(pending[0].Record)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "recall_count") || strings.Contains(s, "last_used_epoch") {
		t.Fatalf("wire JSON must omit local fields: %s", s)
	}

	// 1.10.0-style record without Votes/DisputeArchived/SupersedesID preserves local votes.
	legacy := syncwire.Record{
		ID: id, Kind: string(KindLearning), Title: "wire", Body: "check wire fields",
		CreatedAt: 1_000_000, UpdatedAt: 1_000_000, Status: "active", Confidence: 1.0,
	}
	if out, _, err := e.SyncApply(ctx, legacy); err != nil || out != SyncNoop {
		t.Fatalf("legacy apply: out=%v err=%v", out, err)
	}
	got, _ := e.GetByID(ctx, id)
	if got.UpvoteCount != 1 {
		t.Fatalf("legacy apply lost local votes: %+v", got)
	}
}

func TestSyncCRDTNewerAliasAddedRefUpdatesSearchTextAndFTS(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Body: "always retry idempotent operations on timeout",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := syncwire.Record{
		ID: "alias-ref-1", Kind: string(KindLearning),
		Body: "always retry idempotent operations on timeout!", CreatedAt: 2000, UpdatedAt: 2000,
	}
	if out, canon, err := e.SyncApply(ctx, rec); err != nil || out != SyncReinforced || canon != id {
		t.Fatalf("setup: out=%v canon=%s err=%v", out, canon, err)
	}

	rec.UpdatedAt = 3000
	rec.Refs = []syncwire.Ref{{Type: "file", Value: "addedrefuniquetoken.go"}}
	if out, _, err := e.SyncApply(ctx, rec); err != nil || out != SyncReinforced {
		t.Fatalf("update: out=%v err=%v", out, err)
	}
	r, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.SearchText, "addedrefuniquetoken") {
		t.Fatalf("canonical SearchText omits newly synced anchor: %q", r.SearchText)
	}
	var n int
	if err := e.st.DB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE memories_fts MATCH 'addedrefuniquetoken'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("new anchor lexical candidates = %d, want 1", n)
	}
}

type aliasNonActiveCase struct {
	name         string
	status       string
	supersededBy string
	kind         Kind
	votes        []syncwire.Vote
	wantActive   bool
	wantSup      string
	wantDispute  int
}

func TestSyncApplyAliasNonActiveTransitionsCanonicalAndKeepsAlias(t *testing.T) {
	cases := []aliasNonActiveCase{
		{
			name:         "superseded_with_vote",
			status:       "superseded",
			supersededBy: "canon-replacement",
			kind:         KindLearning,
			votes:        []syncwire.Vote{{SessionID: "s1", Verdict: "outdated", Reason: "old", At: 3000}},
			wantActive:   false,
			wantSup:      "canon-replacement",
			wantDispute:  1,
		},
		{name: "done", status: "done", kind: KindTodo, wantActive: false},
		{name: "resolved", status: "resolved", kind: KindBug, wantActive: false},
		{name: "non_dispute_archived", status: "archived", kind: KindLearning, wantActive: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runSyncApplyAliasNonActiveCase(t, tc)
		})
	}
	t.Run("older_non_active_merges_votes_only", testSyncApplyAliasOlderNonActiveVotesOnly)
}

func runSyncApplyAliasNonActiveCase(t *testing.T, tc aliasNonActiveCase) {
	t.Helper()
	ctx := context.Background()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	body := "uniquealiasnonactivetoken always retry idempotent operations on timeout"
	xID, _, _, err := e.Record(ctx, NewMemory{
		Kind: tc.kind, Title: "canon", Body: body,
	})
	if err != nil {
		t.Fatal(err)
	}

	yID := "alias-" + tc.name
	yRec := syncwire.Record{
		ID: yID, Kind: string(tc.kind), Title: "canon",
		Body: body + "!", CreatedAt: 2_000_000, UpdatedAt: 2_000_000, Status: "active", Confidence: 0.7,
	}
	if out, canon, err := e.SyncApply(ctx, yRec); err != nil || out != SyncReinforced || canon != xID {
		t.Fatalf("initial alias apply: out=%v canon=%s err=%v", out, canon, err)
	}

	// Newer non-active update for Y must transition X and keep alias Y->X.
	yUpdate := yRec
	yUpdate.UpdatedAt = 3_000_000
	yUpdate.Status = tc.status
	yUpdate.SupersededBy = tc.supersededBy
	yUpdate.Votes = tc.votes
	out, canon, err := e.SyncApply(ctx, yUpdate)
	if err != nil || out != SyncUpdated || canon != xID {
		t.Fatalf("non-active alias apply: out=%v canon=%s err=%v", out, canon, err)
	}

	if yGot, err := e.GetByID(ctx, yID); err != nil || yGot != nil {
		t.Fatalf("expected no duplicate row at %s, got rec=%+v err=%v", yID, yGot, err)
	}
	got, err := e.GetByID(ctx, xID)
	if err != nil || got == nil {
		t.Fatalf("GetByID(%s): rec=%+v err=%v", xID, got, err)
	}
	if got.Status != tc.status || got.SupersededBy != tc.supersededBy || got.ActiveDisputeCount != tc.wantDispute {
		t.Fatalf("canonical row = %+v, want status=%s sup=%s dispute=%d", got, tc.status, tc.supersededBy, tc.wantDispute)
	}

	var ftsCount int
	if err := e.st.DB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE memories_fts MATCH 'uniquealiasnonactivetoken'`).Scan(&ftsCount); err != nil {
		t.Fatal(err)
	}
	if ftsCount != 0 {
		t.Fatalf("expected 0 FTS rows for non-active canonical, got %d", ftsCount)
	}

	var mappedCanon string
	var mergedAt int64
	if err := e.st.DB.QueryRow(`SELECT canonical_id, updated_at FROM memory_sync_merges WHERE id = ?`, yID).Scan(&mappedCanon, &mergedAt); err != nil {
		t.Fatalf("alias row missing: %v", err)
	}
	if mappedCanon != xID || mergedAt != 3_000_000 {
		t.Fatalf("alias = (%s, %d), want (%s, 3000000)", mappedCanon, mergedAt, xID)
	}

	// Replay of the exact same non-active record yields SyncNoop.
	if out2, canon2, err := e.SyncApply(ctx, yUpdate); err != nil || out2 != SyncNoop || canon2 != xID {
		t.Fatalf("replay: out=%v canon=%s err=%v", out2, canon2, err)
	}

	// Tombstone for Y resolves through the preserved alias and deletes X.
	tomb := syncwire.Record{ID: yID, Deleted: true, UpdatedAt: 4_000_000}
	if out3, _, err := e.SyncApply(ctx, tomb); err != nil || out3 != SyncTombstoned {
		t.Fatalf("tombstone via alias: out=%v err=%v", out3, err)
	}
	if xGot, err := e.GetByID(ctx, xID); err != nil || xGot != nil {
		t.Fatalf("expected canonical %s deleted via alias tombstone, got rec=%+v err=%v", xID, xGot, err)
	}
}

func testSyncApplyAliasOlderNonActiveVotesOnly(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(5_000_000)))
	body := "older non active alias vote merge keeps canonical active"
	xID, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "x", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	yRec := syncwire.Record{
		ID: "alias-older", Kind: string(KindLearning), Title: "x",
		Body: body + "!", CreatedAt: 2_000_000, UpdatedAt: 2_000_000, Status: "active", Confidence: 0.7,
	}
	if out, canon, err := e.SyncApply(ctx, yRec); err != nil || out != SyncReinforced || canon != xID {
		t.Fatalf("alias setup: out=%v canon=%s err=%v", out, canon, err)
	}

	olderUpdate := yRec
	olderUpdate.UpdatedAt = 2_500_000 // <= local.updatedAt (5_000_000)
	olderUpdate.Status = "superseded"
	olderUpdate.SupersededBy = "other"
	olderUpdate.Votes = []syncwire.Vote{{SessionID: "s-old", Verdict: "noisy", Reason: "meh", At: 2_500_000}}
	out, canon, err := e.SyncApply(ctx, olderUpdate)
	if err != nil || out != SyncUpdated || canon != xID {
		t.Fatalf("older non-active apply: out=%v canon=%s err=%v", out, canon, err)
	}
	if yGot, err := e.GetByID(ctx, "alias-older"); err != nil || yGot != nil {
		t.Fatalf("expected no duplicate row for alias-older, got rec=%+v err=%v", yGot, err)
	}
	got, err := e.GetByID(ctx, xID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "active" || got.NoiseCount != 1 {
		t.Fatalf("expected active with NoiseCount=1, got %+v", got)
	}
}

func TestSyncApplyReinforcePreservesConfidenceBump(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		start    float64
		incoming float64
		want     float64
	}{
		{name: "equal_confidence", start: 0.5, incoming: 0.5, want: 0.6},
		{name: "higher_bump_than_incoming", start: 0.5, incoming: 0.55, want: 0.6},
		{name: "capped_at_one", start: 0.95, incoming: 0.5, want: 1.0},
		{name: "incoming_beats_bump", start: 0.5, incoming: 0.9, want: 0.9},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
			body := "reinforce confidence preservation test body " + tc.name
			id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.st.DB.Exec(`UPDATE memories SET confidence = ? WHERE id = ?`, tc.start, id); err != nil {
				t.Fatal(err)
			}

			rec := syncwire.Record{
				ID:         "inc-" + tc.name,
				Kind:       string(KindLearning),
				Body:       body + "!",
				CreatedAt:  2_000_000,
				UpdatedAt:  2_000_000,
				Status:     "active",
				Confidence: tc.incoming,
			}
			out, canon, err := e.SyncApply(ctx, rec)
			if err != nil || out != SyncReinforced || canon != id {
				t.Fatalf("SyncApply: out=%v canon=%s err=%v", out, canon, err)
			}
			got, err := e.GetByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(got.Confidence-tc.want) > 1e-9 {
				t.Fatalf("Confidence = %v, want %v", got.Confidence, tc.want)
			}
		})
	}
}

func TestAliasReinforcementCannotRewindCanonicalVersion(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	ctx := t.Context()
	original := syncwire.Record{
		ID: "original", Kind: "decision", Body: "reset the worker between jobs on the main queue",
		CreatedAt: 4000, UpdatedAt: 5000, ReinforcementCount: 2,
	}
	if out, _, err := e.SyncApply(ctx, original); err != nil || out != SyncInserted {
		t.Fatalf("seed: %v, %v", out, err)
	}
	alias := original
	alias.ID, alias.CreatedAt, alias.UpdatedAt = "copy", 2000, 3000
	alias.ReinforcementCount = 20
	if out, id, err := e.SyncApply(ctx, alias); err != nil || out != SyncReinforced || id != original.ID {
		t.Fatalf("merge: %v, %s, %v", out, id, err)
	}
	stale := original
	stale.UpdatedAt = 4500
	stale.Body = "stale instructions should never overwrite this memory"
	if out, _, err := e.SyncApply(ctx, stale); err != nil || out != SyncNoop {
		t.Fatalf("stale edit changed canonical content: %v, %v", out, err)
	}
	m, err := e.GetByID(ctx, original.ID)
	if err != nil || m == nil || m.Body != original.Body || m.UpdatedAt != original.UpdatedAt || m.ReinforcementCount != 3 {
		t.Fatalf("canonical memory after merge: %+v, %v", m, err)
	}
}
