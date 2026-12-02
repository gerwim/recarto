package remotesync

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/gitctx"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/snapshot"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncserver"
)

// unixHTTPClient starts handler on a unix-domain-socket listener. This
// sandbox's loopback TCP is unreachable (a freshly net.Listen'd 127.0.0.1
// port refuses connections even from the same process), so httptest.Server
// cannot be used here; a unix socket exercises the identical net/http server
// and client machinery unaffected by that restriction.
func unixHTTPClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

// machine bundles one "machine's" local store/engine/Syncer against a shared
// in-process sync server.
type machine struct {
	eng *memory.Engine
	st  *store.Store
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eng := memory.New(st, ledger.New(st), clock.Real{})
	return &machine{eng: eng, st: st}
}

func (m *machine) syncer(t *testing.T, httpClient *http.Client, repoKey string) *Syncer {
	t.Helper()
	return &Syncer{
		repoKey: repoKey,
		client:  &Client{BaseURL: "http://unix", Key: "s3cret", HTTP: httpClient},
		eng:     m.eng,
		st:      m.st,
	}
}

func newSharedServer(t *testing.T) *http.Client {
	t.Helper()
	srv := syncserver.New("s3cret", filepath.Join(t.TempDir(), "serverdata"))
	t.Cleanup(func() { _ = srv.Close() })
	return unixHTTPClient(t, srv.Handler())
}

type handlerRoundTripper struct {
	h http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func newInProcessServer(t *testing.T) *http.Client {
	t.Helper()
	srv := syncserver.New("s3cret", filepath.Join(t.TempDir(), "serverdata"))
	t.Cleanup(func() { _ = srv.Close() })
	return &http.Client{Transport: handlerRoundTripper{h: srv.Handler()}}
}

func newFakeMachine(t *testing.T, clk clock.Clock) *machine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eng := memory.New(st, ledger.New(st), clk)
	return &machine{eng: eng, st: st}
}

func TestTwoMachinesConvergeOnRecordedMemory(t *testing.T) {
	httpClient := newSharedServer(t)
	repoKey := "repo-abc"

	a := newMachine(t)
	b := newMachine(t)
	syncA := a.syncer(t, httpClient, repoKey)
	syncB := b.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	id, _, _, err := a.eng.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "t", Body: "always vendor modules for reproducible builds",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := b.eng.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("machine B did not receive A's recorded memory")
	}
	if got.Body != "always vendor modules for reproducible builds" {
		t.Fatalf("body mismatch after sync: %+v", got)
	}
}

func TestIndependentAuthoringConverges(t *testing.T) {
	httpClient := newSharedServer(t)
	repoKey := "repo-conv"

	a := newMachine(t)
	b := newMachine(t)
	syncA := a.syncer(t, httpClient, repoKey)
	syncB := b.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	if _, _, _, err := a.eng.Record(ctx, memory.NewMemory{
		Kind: memory.KindPreference, Title: "t", Body: "prefer tabs over spaces in this repo",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := b.eng.Record(ctx, memory.NewMemory{
		Kind: memory.KindPreference, Title: "t", Body: "prefer tabs over spaces in this repo!",
	}); err != nil {
		t.Fatal(err)
	}

	// A pushes, B pulls+pushes (order chosen so B's independent authoring meets
	// A's on the server and reinforces rather than duplicating).
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncA.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	countActive := func(m *machine) int {
		recs, err := m.eng.List(ctx, memory.ListFilter{Kind: memory.KindPreference})
		if err != nil {
			t.Fatal(err)
		}
		return len(recs)
	}
	if n := countActive(a); n != 1 {
		t.Errorf("machine A should have converged to 1 preference memory, got %d", n)
	}
	if n := countActive(b); n != 1 {
		t.Errorf("machine B should have converged to 1 preference memory, got %d", n)
	}
}

func TestForgetPropagatesAndDoesNotResurrect(t *testing.T) {
	httpClient := newSharedServer(t)
	repoKey := "repo-forget"

	a := newMachine(t)
	b := newMachine(t)
	syncA := a.syncer(t, httpClient, repoKey)
	syncB := b.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	id, _, _, err := a.eng.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "t", Body: "ephemeral shared note"})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.eng.GetByID(ctx, id); got == nil {
		t.Fatal("setup: B should have the memory before forgetting it")
	}

	if ok, err := a.eng.Forget(ctx, id, "no longer relevant"); err != nil || !ok {
		t.Fatalf("Forget: ok=%v err=%v", ok, err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.eng.GetByID(ctx, id); got != nil {
		t.Fatalf("B should no longer have the forgotten memory: %+v", got)
	}

	// B's own subsequent sync cycle must not resurrect it (no leftover local
	// authoring queues it back up).
	if err := syncB.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.eng.GetByID(ctx, id); got != nil {
		t.Fatalf("a later sync cycle resurrected the forgotten memory: %+v", got)
	}
}

// TestForgetThenStaleSnapshotDoesNotResurrect reproduces the round-7 gap at
// the full two-machine integration layer: the exact session-start sequence
// (pull tombstone → import a stale committed snapshot) must not resurrect a
// memory the fleet already forgot, and must not re-queue it for push.
func TestForgetThenStaleSnapshotDoesNotResurrect(t *testing.T) {
	httpClient := newSharedServer(t)
	repoKey := "repo-forget-snapshot"

	a := newMachine(t)
	b := newMachine(t)
	syncA := a.syncer(t, httpClient, repoKey)
	syncB := b.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	id, _, _, err := a.eng.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "t", Body: "ephemeral shared note for snapshot test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := b.eng.GetByID(ctx, id)
	if err != nil || before == nil {
		t.Fatalf("setup: B should have the memory before forgetting it: %v %v", before, err)
	}

	// B has a stale committed .recarto/memory.jsonl that still lists this id —
	// e.g. checked into the repo before the memory was forgotten anywhere.
	repoDir := t.TempDir()
	snapPath := filepath.Join(repoDir, ".recarto", "memory.jsonl")
	if err := os.MkdirAll(filepath.Dir(snapPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, []byte(
		`{"id":"`+id+`","kind":"learning","title":"t","body":"ephemeral shared note for snapshot test","confidence":1,"created_at":`+
			strconv.FormatInt(before.CreatedAt, 10)+`}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// A forgets the memory and pushes the tombstone.
	if ok, err := a.eng.Forget(ctx, id, "no longer relevant"); err != nil || !ok {
		t.Fatalf("Forget: ok=%v err=%v", ok, err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// B's session-start sequence: pull (learns the tombstone, deletes the row),
	// then import the stale snapshot (must NOT resurrect it).
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.eng.GetByID(ctx, id); got != nil {
		t.Fatalf("setup: B should have deleted the memory after pulling the tombstone: %+v", got)
	}
	ins, err := snapshot.SyncOnSessionStart(ctx, b.eng, b.st, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if ins != 0 {
		t.Fatalf("importing the stale snapshot must not insert the forgotten memory, got %d", ins)
	}
	if got, _ := b.eng.GetByID(ctx, id); got != nil {
		t.Fatalf("stale snapshot import resurrected a forgotten memory: %+v", got)
	}

	// B's subsequent push must not re-send it (the import must not have queued
	// it in the outbox).
	if err := syncB.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncA.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.eng.GetByID(ctx, id); got != nil {
		t.Fatalf("A must not see the forgotten memory reappear via B's push: %+v", got)
	}
}

func TestOfflineServerIsNonBlockingAndCatchesUpLater(t *testing.T) {
	ctx := context.Background()
	repoKey := "repo-offline"

	// A syncer pointed at an address nothing is listening on.
	deadClient := &http.Client{Timeout: 200 * time.Millisecond}
	m := newMachine(t)
	syncer := &Syncer{
		repoKey: repoKey,
		client:  &Client{BaseURL: "http://127.0.0.1:1", Key: "s3cret", HTTP: deadClient},
		eng:     m.eng,
		st:      m.st,
	}

	id, _, _, err := m.eng.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "t", Body: "recorded while offline"})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncer.Once(ctx); err == nil {
		t.Fatal("expected an error syncing against an unreachable server")
	}
	// Local operation must be entirely unaffected by the sync failure.
	if got, _ := m.eng.GetByID(ctx, id); got == nil {
		t.Fatal("local record must survive an offline sync attempt")
	}
	pending, err := m.eng.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("the unpushed record must remain queued for the next attempt, got %+v", pending)
	}

	// Now bring the server up and catch up.
	httpClient := newSharedServer(t)
	syncer.client = &Client{BaseURL: "http://unix", Key: "s3cret", HTTP: httpClient}
	if err := syncer.Once(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err = m.eng.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("catching up should clear the outbox, got %+v", pending)
	}
}

func TestBootstrapDoesNotCreateGraphTables(t *testing.T) {
	httpClient := newSharedServer(t)
	repoKey := "repo-bootstrap"

	a := newMachine(t)
	b := newMachine(t)
	syncA := a.syncer(t, httpClient, repoKey)
	syncB := b.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	topics := []string{
		"caching layers should invalidate on write not on read",
		"goroutine leaks happen when a context is never cancelled",
		"prefer table-driven tests for parser edge cases",
		"database migrations must be idempotent under retry",
		"http clients need an explicit timeout or they hang forever",
		"json field names should stay stable across releases",
		"retry loops need jittered backoff to avoid thundering herds",
		"logging secrets is a recurring incident source",
		"feature flags should default to the safe behavior",
		"index rebuilds are expensive so gate them behind a budget",
	}
	for _, body := range topics {
		if _, _, _, err := a.eng.Record(ctx, memory.NewMemory{
			Kind: memory.KindLearning, Title: "t", Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	// Fresh clone / fresh ephemeral VM bootstrap: cursor 0.
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	recs, err := b.eng.List(ctx, memory.ListFilter{Kind: memory.KindLearning})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 10 {
		t.Fatalf("bootstrap should pull all 10 memories, got %d", len(recs))
	}

	var graphRows int
	if err := b.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM files`).Scan(&graphRows); err != nil {
		t.Fatal(err)
	}
	if graphRows != 0 {
		t.Fatalf("sync must never populate the code graph, found %d files rows", graphRows)
	}
}

func TestRepoKeyRootCommitStableAcrossDifferentLocalRepoIDs(t *testing.T) {
	gcA := gitctx.Context{RepoID: "aaaaaaaaaaaaaaaa", RootCommit: "deadbeefcafef00d"}
	gcB := gitctx.Context{RepoID: "bbbbbbbbbbbbbbbb", RootCommit: "deadbeefcafef00d"}
	keyA, okA := RepoKey(gcA)
	keyB, okB := RepoKey(gcB)
	if !okA || !okB {
		t.Fatalf("RepoKey should resolve for both: okA=%v okB=%v", okA, okB)
	}
	if keyA != keyB {
		t.Fatalf("same RootCommit must yield the same sync key regardless of local RepoID: %q != %q", keyA, keyB)
	}
}

func TestRepoKeyDisabledWithoutRootCommitOrOverride(t *testing.T) {
	_, ok := RepoKey(gitctx.Context{RepoID: "x"})
	if ok {
		t.Fatal("RepoKey must report disabled when there is no RootCommit and no override")
	}
}

func TestMicroVMDisputeConvergenceAndBootstrap(t *testing.T) {
	httpClient := newInProcessServer(t)
	repoKey := "repo-microvm-dispute"
	clk := clock.NewFake(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))

	origin := newFakeMachine(t, clk)
	vm1 := newFakeMachine(t, clk)
	vm2 := newFakeMachine(t, clk)
	vm3 := newFakeMachine(t, clk)

	syncOrigin := origin.syncer(t, httpClient, repoKey)
	syncVM1 := vm1.syncer(t, httpClient, repoKey)
	syncVM2 := vm2.syncer(t, httpClient, repoKey)
	syncVM3 := vm3.syncer(t, httpClient, repoKey)
	ctx := context.Background()

	id, _, _, err := origin.eng.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "flaky flag", Body: "unique_microvm_dispute_token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncOrigin.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// vm1 and vm2 each pull into fresh stores and submit 1 independent dispute.
	if err := syncVM1.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncVM2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if r1, err := vm1.eng.Rate(ctx, memory.RateInput{
		ID: id, SessionID: "vm1-sess", Verdict: memory.VerdictOutdated, Reason: "vm1 stale",
	}); err != nil || r1.Action != memory.RateActionDisputed {
		t.Fatalf("vm1 rate: %+v, err=%v", r1, err)
	}
	if r2, err := vm2.eng.Rate(ctx, memory.RateInput{
		ID: id, SessionID: "vm2-sess", Verdict: memory.VerdictIncorrect, Reason: "vm2 wrong",
	}); err != nil || r2.Action != memory.RateActionDisputed {
		t.Fatalf("vm2 rate: %+v, err=%v", r2, err)
	}

	// Both push concurrently to server -> server converges to archived.
	if err := syncVM1.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncVM2.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// vm3 (fresh microVM) pulls initial state -> receives archived + all vote/dispute state, excluded from FTS.
	if err := syncVM3.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := vm3.eng.GetByID(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("vm3 GetByID: %+v, err=%v", got, err)
	}
	if got.Status != "archived" || !got.DisputeArchived || got.DownvoteCount != 2 || got.ActiveDisputeCount != 2 || len(got.Votes) != 2 {
		t.Fatalf("vm3 converged record = %+v", got)
	}
	var ftsCount int
	if err := vm3.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories_fts WHERE memory_id = ?`, id).Scan(&ftsCount); err != nil || ftsCount != 0 {
		t.Fatalf("vm3 ftsCount = %d, want 0 (archived must be excluded from FTS)", ftsCount)
	}
}

func TestAnchorHashSyncAcrossFreshMicroVMAndReverify(t *testing.T) {
	httpClient := newInProcessServer(t)
	repoKey := "repo-anchor-sync"
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))

	resA := &testAnchorResolver{hashes: map[string]string{"Svc.Run": "ffff1111ffff1111"}}
	resB := &testAnchorResolver{hashes: map[string]string{"Svc.Run": "1111222211112222"}}

	mA := newFakeMachine(t, clk)
	mA.eng.SetRefResolver(resA)
	syncA := mA.syncer(t, httpClient, repoKey)

	id, _, _, err := mA.eng.Record(ctx, memory.NewMemory{
		Kind:     memory.KindLearning,
		Title:    "Svc.Run contract",
		Body:     "Svc.Run validates input before calling store",
		Worktree: "/wtA",
		Refs:     []memory.Ref{{Type: memory.RefSymbol, Value: "Svc.Run"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := syncA.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if err := syncA.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	// Fresh microVM (Machine B) pulls from server and has modified code.
	mB := newFakeMachine(t, clk)
	mB.eng.SetRefResolver(resB)
	syncB := mB.syncer(t, httpClient, repoKey)
	if err := syncB.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	recB, err := mB.eng.GetByID(ctx, id)
	if err != nil || recB == nil {
		t.Fatalf("Machine B GetByID: %+v, err=%v", recB, err)
	}
	if len(recB.Refs) != 1 || recB.Refs[0].AnchorHash != "ffff1111ffff1111" {
		t.Fatalf("Machine B did not retain synced anchor_hash: %+v", recB.Refs)
	}
	if _, drifted, err := mB.eng.EvaluateRefs(ctx, "/wtB", recB); err != nil || len(drifted) != 1 || drifted[0].Value != "Svc.Run" {
		t.Fatalf("Machine B did not detect drift immediately: drifted=%v err=%v", drifted, err)
	}

	// Machine B re-verifies at a newer timestamp and pushes refreshed anchor_hash back through server.
	clk.Advance(time.Minute)
	if _, err := mB.eng.Rate(ctx, memory.RateInput{
		ID: id, SessionID: "vmB-sess", Verdict: memory.VerdictVerified, Worktree: "/wtB",
	}); err != nil {
		t.Fatal(err)
	}
	if err := syncB.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Machine A pulls and receives the refreshed anchor_hash.
	if err := syncA.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	recA, err := mA.eng.GetByID(ctx, id)
	if err != nil || recA == nil {
		t.Fatalf("Machine A GetByID: %+v, err=%v", recA, err)
	}
	if len(recA.Refs) != 1 || recA.Refs[0].AnchorHash != "1111222211112222" {
		t.Fatalf("Machine A did not receive refreshed anchor_hash: %+v", recA.Refs)
	}
	if recA.LastVerifiedAt != clk.Now().UnixMilli() {
		t.Fatalf("Machine A LastVerifiedAt = %d, want %d", recA.LastVerifiedAt, clk.Now().UnixMilli())
	}
}

type testAnchorResolver struct {
	hashes map[string]string
}

func (r *testAnchorResolver) Dangling(_ context.Context, _ string, _ []memory.Ref) ([]memory.Ref, error) {
	return nil, nil
}

func (r *testAnchorResolver) ResolveRefs(_ context.Context, _ string, refs []memory.Ref) ([]memory.ResolvedRef, bool, error) {
	out := make([]memory.ResolvedRef, 0, len(refs))
	for _, ref := range refs {
		if ref.Type != memory.RefFile && ref.Type != memory.RefSymbol {
			continue
		}
		out = append(out, memory.ResolvedRef{Ref: ref, Present: true, Hash: r.hashes[ref.Value]})
	}
	return out, true, nil
}
