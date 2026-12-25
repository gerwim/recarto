package graph

import (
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

// resolveBenchEngine opens an indexed benchmark store. These tests rewrite
// resolution data, so point RECARTO_BENCH_STORE at a disposable copy.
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

// Use the production resolver for both measurements. Repeating the
// strategies in a test can silently benchmark a different graph.
func TestResolveBenchHeadline(t *testing.T) {
	runResolveBench(t, noopProgress{})
}

func TestResolveBenchProfile(t *testing.T) {
	runResolveBench(t, &resolveTimer{t: t})
}

func runResolveBench(t *testing.T, progress Progress) {
	t.Helper()
	e, wt := resolveBenchEngine(t)
	start := time.Now()
	if err := e.Resolve(t.Context(), wt, progress); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	dur := time.Since(start)
	progress.Done()
	digest, cands, callRes, nonCallRes := resolvedDigest(t, e)
	t.Logf("RESOLVE total=%s candidates=%d call_resolved=%d noncall_resolved=%d digest=%s",
		dur.Round(time.Millisecond), cands, callRes, nonCallRes, digest)
}

type resolveTimer struct {
	noopProgress
	t     *testing.T
	phase string
	start time.Time
}

func (p *resolveTimer) Phase(next string) {
	p.Done()
	p.phase = next
	p.start = time.Now()
}

func (p *resolveTimer) Done() {
	if p.phase != "" {
		p.t.Logf("STEP %s %s", p.phase, time.Since(p.start).Round(time.Millisecond))
		p.phase = ""
	}
}
