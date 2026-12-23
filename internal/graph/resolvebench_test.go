package graph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/store/storetest"
)

// resolveBenchEngine opens the store named by RECARTO_BENCH_STORE (a real,
// already-indexed store such as graphql-platform) and returns an Engine over it.
// Skips when the env var is unset so the normal `go test ./...` never touches it.
func resolveBenchEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	path := os.Getenv("RECARTO_BENCH_STORE")
	if path == "" {
		t.Skip("set RECARTO_BENCH_STORE=/path/to/store.db to run the resolve benchmark")
	}
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { storetest.Close(t, st) })
	e, err := New(st, ledger.New(st), clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	t.Cleanup(e.Close)
	var wt string
	if err := st.DB.QueryRow(`SELECT worktree FROM files LIMIT 1`).Scan(&wt); err != nil {
		t.Fatalf("worktree: %v", err)
	}
	var nf, nn, ne int
	if err := st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM files),
		(SELECT COUNT(*) FROM nodes), (SELECT COUNT(*) FROM edges)`).Scan(&nf, &nn, &ne); err != nil {
		t.Fatal(err)
	}
	t.Logf("store=%s worktree=%s files=%d nodes=%d edges=%d", path, wt, nf, nn, ne)
	return e, wt
}

// resolvedDigest fingerprints the full resolution result so an optimization can be
// proven byte-identical to the baseline. Node ids are stable within one store, so
// digests computed before and after a code change on the SAME store are comparable.
func resolvedDigest(t *testing.T, e *Engine) (string, int, int, int) {
	t.Helper()
	h := sha256.New() // hash.Hash.Write never returns an error.
	rows, err := e.st.DB.Query(`SELECT edge_id, dst_node_id, CAST(ROUND(confidence,4) AS TEXT), method
		FROM edge_candidates ORDER BY edge_id, dst_node_id, method`)
	if err != nil {
		t.Fatal(err)
	}
	cands := 0
	for rows.Next() {
		var eid, dst, conf, method string
		if err := rows.Scan(&eid, &dst, &conf, &method); err != nil {
			storetest.Close(t, rows)
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(h, "C\x1f%s\x1f%s\x1f%s\x1f%s\x1e", eid, dst, conf, method)
		cands++
	}
	storetest.Close(t, rows)

	callResolved, nonCallResolved := 0, 0
	rows, err = e.st.DB.Query(`SELECT id, kind, COALESCE(dst_node_id,'') FROM edges
		WHERE dst_name <> '' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, kind, dst string
		if err := rows.Scan(&id, &kind, &dst); err != nil {
			storetest.Close(t, rows)
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(h, "E\x1f%s\x1f%s\x1f%s\x1e", id, kind, dst)
		if dst != "" {
			if kind == "calls" {
				callResolved++
			} else {
				nonCallResolved++
			}
		}
	}
	storetest.Close(t, rows)
	return hex.EncodeToString(h.Sum(nil)), cands, callResolved, nonCallResolved
}

// TestResolveBenchHeadline runs the full Engine.Resolve once and reports wall time
// plus the resolution digest — the headline baseline/after number. The digest must
// stay byte-identical across optimizations (no regressions).
func TestResolveBenchHeadline(t *testing.T) {
	e, wt := resolveBenchEngine(t)
	ctx := context.Background()
	start := time.Now()
	if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	dur := time.Since(start)
	digest, cands, callRes, nonCallRes := resolvedDigest(t, e)
	t.Logf("RESOLVE total=%s candidates=%d call_resolved=%d noncall_resolved=%d digest=%s",
		dur.Round(time.Millisecond), cands, callRes, nonCallRes, digest)
}

// TestResolveBenchProfile times each sub-step of the CURRENT full Resolve in order,
// inside one WriteTxBulk (the production resolve connection profile), using the real
// package strategy constants and fold helpers so it never drifts from resolve.go. It
// leaves the store resolved and prints the digest.
func TestResolveBenchProfile(t *testing.T) {
	e, wt := resolveBenchEngine(t)
	ctx := context.Background()

	var hasOthers int
	if err := e.st.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM files WHERE worktree <> ?)`, wt).Scan(&hasOthers); err != nil {
		t.Fatal(err)
	}
	single := hasOthers == 0
	t.Logf("single-worktree store = %v", single)

	total := time.Now()
	if err := e.st.WriteTxBulk(ctx, func(c store.Conn) error {
		step := func(name string, fn func() (int64, error)) {
			start := time.Now()
			n, err := fn()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			t.Logf("STEP %-22s %10s rows=%d", name, time.Since(start).Round(time.Millisecond), n)
		}
		exec := func(sql string, args ...any) func() (int64, error) {
			return func() (int64, error) {
				res, err := c.ExecContext(ctx, sql, args...)
				if err != nil {
					return 0, err
				}
				return res.RowsAffected()
			}
		}

		step("drop idx_dst", exec(`DROP INDEX IF EXISTS idx_edge_candidates_dst`))
		step("clear candidates", func() (int64, error) { return 0, clearCallCandidates(ctx, c, wt, single) })
		step("non-call edges", func() (int64, error) { return 0, resolveNonCallEdges(ctx, c, wt) })

		// Call-edge resolution via the exact production helpers: shared maps, the
		// fold-per-strategy passes, S6, then the winner write-back.
		var m *resolveMaps
		step("build maps", func() (int64, error) {
			var err error
			m, err = buildResolveMaps(ctx, c, wt)
			return 0, err
		})
		step("build recv_types", func() (int64, error) { return 0, buildReceiverTypes(ctx, c, wt, m) })
		step("local + S1 self", func() (int64, error) {
			return 0, resolveLocalAndSelf(ctx, c, m)
		})
		step("S2 typed (shared)", func() (int64, error) {
			return 0, foldStrategy(ctx, c, m, stratTypedReceiver+returningCandidates, wt)
		})
		step("S2b inherited", func() (int64, error) {
			return 0, foldStrategy(ctx, c, m, stratInherited+returningCandidates, wt)
		})
		step("S3 static", func() (int64, error) {
			return 0, resolveStatic(ctx, c, m)
		})
		step("S4 iface (shared)", func() (int64, error) {
			return 0, foldStrategy(ctx, c, m, stratInterface+returningCandidates, wt)
		})
		step("S5 name", func() (int64, error) { return 0, resolveNameFallback(ctx, c, m) })
		step("S6 ctor", func() (int64, error) { return 0, resolveImplicitConstructors(ctx, c, m) })
		step("denormalize", func() (int64, error) { return 0, applyWinners(ctx, c, m.calls) })
		step("dependent calls", func() (int64, error) {
			return 0, resolveDependentCalls(ctx, c, wt, true)
		})
		step("rebuild idx_dst", exec(`CREATE INDEX IF NOT EXISTS idx_edge_candidates_dst ON edge_candidates(dst_node_id)`))
		step("analyze", func() (int64, error) {
			if _, err := c.ExecContext(ctx, `PRAGMA analysis_limit=1000`); err != nil {
				return 0, err
			}
			res, err := c.ExecContext(ctx, `ANALYZE`)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		})
		step("drop recv_types", exec(`DROP TABLE IF EXISTS recv_types`))
		return nil
	}); err != nil {
		t.Fatalf("profile tx: %v", err)
	}
	t.Logf("PROFILE total=%s", time.Since(total).Round(time.Millisecond))

	digest, cands, callRes, nonCallRes := resolvedDigest(t, e)
	t.Logf("RESOLVE candidates=%d call_resolved=%d noncall_resolved=%d digest=%s",
		cands, callRes, nonCallRes, digest)
}
