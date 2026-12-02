package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ids"
)

func insertSyntheticMemory(t *testing.T, e *Engine, id, status string) {
	t.Helper()
	now := e.clk.Now().UnixMilli()
	_, err := e.st.DB.ExecContext(context.Background(),
		`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
		 VALUES (?, 'learning', 'title', 'body', 'manual', ?, ?, ?)`,
		id, status, now, now)
	if err != nil {
		t.Fatalf("insert memory %q: %v", id, err)
	}
}

func TestResolveID(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()

	id1 := "019f2cd8-ebcd-7abf-90ea-b1fede977d31"
	id2 := "019f2cd8-ebcd-7abf-90ea-b1fede888e42"
	id3 := "019f2cd9-0001-7abf-90ea-b1fede977d31" // shares last 8 chars with id1
	idArch := "019f2cda-1111-7abf-90ea-c0ffee123456"
	insertSyntheticMemory(t, e, id1, "active")
	insertSyntheticMemory(t, e, id2, "active")
	insertSyntheticMemory(t, e, id3, "active")
	insertSyntheticMemory(t, e, idArch, "archived")

	// Exact full UUID (with and without brackets, uppercase).
	for _, q := range []string{id1, "[" + id1 + "]", strings.ToUpper(id1)} {
		got, ok, err := e.ResolveID(ctx, q)
		if err != nil || !ok || got != id1 {
			t.Fatalf("ResolveID(%q) = (%q, %v, %v), want (%q, true, nil)", q, got, ok, err, id1)
		}
	}

	// Unique 8-char suffix (with and without brackets, uppercase).
	for _, q := range []string{"de888e42", "[DE888E42]"} {
		got, ok, err := e.ResolveID(ctx, q)
		if err != nil || !ok || got != id2 {
			t.Fatalf("ResolveID(%q) = (%q, %v, %v), want (%q, true, nil)", q, got, ok, err, id2)
		}
	}

	// Unique 6-char and hyphenated prefixes.
	got, ok, err := e.ResolveID(ctx, "019f2cda")
	if err != nil || !ok || got != idArch {
		t.Fatalf("ResolveID(archived prefix) = (%q, %v, %v), want (%q, true, nil)", got, ok, err, idArch)
	}
	got, ok, err = e.ResolveID(ctx, "019f2cd9-0001")
	if err != nil || !ok || got != id3 {
		t.Fatalf("ResolveID(hyphenated prefix) = (%q, %v, %v), want (%q, true, nil)", got, ok, err, id3)
	}

	// Misplaced hyphen must not match.
	if got, ok, err := e.ResolveID(ctx, "019f2c-d90001"); err != nil || ok || got != "" {
		t.Fatalf("ResolveID(misplaced hyphen) = (%q, %v, %v), want ('', false, nil)", got, ok, err)
	}

	// <6 hex chars or SQL wildcards must not match.
	for _, bad := range []string{"", "de888", "%%%%%%", "______"} {
		if got, ok, err := e.ResolveID(ctx, bad); err != nil || ok || got != "" {
			t.Fatalf("ResolveID(%q) = (%q, %v, %v), want ('', false, nil)", bad, got, ok, err)
		}
	}

	// Ambiguous suffix (id1 and id3 both end in de977d31).
	_, ok, err = e.ResolveID(ctx, "["+ids.Short(id1)+"]")
	var amb *AmbiguousIDError
	if ok || !errors.As(err, &amb) {
		t.Fatalf("ResolveID(ambiguous suffix) = (ok=%v, err=%v), want AmbiguousIDError", ok, err)
	}
	if len(amb.Matches) != 2 || amb.Matches[0] != id1 || amb.Matches[1] != id3 {
		t.Fatalf("AmbiguousIDError.Matches = %v, want [%s %s]", amb.Matches, id1, id3)
	}
}
