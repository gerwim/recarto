package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

func isolateSecretFilterConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if content != "" {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("RECARTO_CONFIG", p)
	return p
}

func countTableRows(t *testing.T, st *store.Store, table string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertNoSecretLeak(t *testing.T, err error, secret string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected rejection, got nil")
	}
	var rej *secretfilter.RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("expected *secretfilter.RejectedError, got %T: %v", err, err)
	}
	if secret != "" && strings.Contains(err.Error(), secret) {
		t.Fatalf("error %q leaked secret %q", err.Error(), secret)
	}
}

func TestRecordRejectsSecretsWithoutPersisting(t *testing.T) {
	isolateSecretFilterConfig(t, "")
	ctx := context.Background()
	e, st, _ := newTestEngineWithFakeClock(t)

	// Seed an existing memory so we can also verify near-dup reinforcement is not triggered
	// and RecordReplacing leaves it untouched.
	seedID, _, _, err := e.Record(ctx, NewMemory{
		Kind:  KindLearning,
		Title: "stripe webhook setup",
		Body:  "stripe webhook setup uses signing secret from env",
	})
	if err != nil {
		t.Fatal(err)
	}
	baseMems := countTableRows(t, st, "memories")
	baseOutbox := countTableRows(t, st, "memory_sync_outbox")

	jwt := "eyJ" + "hbGciOiJIUzM4NCJ9." + "eyJzdWIiOiJhYmNkZWYifQ." + "AbCdEfGhIjKlMnOpQrStUvWxYz012345-"
	passphrase := "Correct Horse Battery Staple 29!"
	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	synthPass := "SyntheticActual" + "Password987!"

	cases := []struct {
		name   string
		nm     NewMemory
		secret string
	}{
		{
			name:   "title_jwt",
			nm:     NewMemory{Kind: KindLearning, Title: "token " + jwt, Body: "safe body"},
			secret: jwt,
		},
		{
			name:   "body_jwt_sentence_period",
			nm:     NewMemory{Kind: KindLearning, Title: "safe title", Body: "The previous token was " + jwt + "."},
			secret: jwt,
		},
		{
			name:   "body_basic_auth_non_reserved_example_host",
			nm:     NewMemory{Kind: KindLearning, Title: "safe title", Body: "https://admin:" + synthPass + "@api.example-business.com/path"},
			secret: synthPass,
		},
		{
			name:   "body_conn_str_non_reserved_example_host",
			nm:     NewMemory{Kind: KindLearning, Title: "safe title", Body: `connection_string = "postgres://admin:` + synthPass + `@api.example-business.com/app"`},
			secret: synthPass,
		},
		{
			name:   "body_passphrase",
			nm:     NewMemory{Kind: KindLearning, Title: "safe title", Body: `password = "` + passphrase + `"`},
			secret: passphrase,
		},
		{
			name: "tags_gh",
			nm: NewMemory{
				Kind: KindLearning, Title: "safe", Body: "safe",
				Refs: []Ref{{Type: RefTag, Value: gh}},
			},
			secret: gh,
		},
		{
			name: "extra_root_cause",
			nm: NewMemory{
				Kind: KindBug, Title: "bug", Body: "bug",
				Extra: map[string]any{"root_cause": "leaked " + gh, "tags": []string{"safe"}},
			},
			secret: gh,
		},
		{
			name: "extra_tags_slice",
			nm: NewMemory{
				Kind: KindBug, Title: "bug", Body: "bug",
				Extra: map[string]any{"tags": []string{gh}},
			},
			secret: gh,
		},
		{
			name: "extra_secret_map_key",
			nm: NewMemory{
				Kind: KindBug, Title: "bug", Body: "bug",
				Extra: map[string]any{gh: "ok"},
			},
			secret: gh,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := e.Record(ctx, tc.nm)
			assertNoSecretLeak(t, err, tc.secret)
			if got := countTableRows(t, st, "memories"); got != baseMems {
				t.Fatalf("memories count = %d, want %d", got, baseMems)
			}
			if got := countTableRows(t, st, "memory_sync_outbox"); got != baseOutbox {
				t.Fatalf("outbox count = %d, want %d", got, baseOutbox)
			}
			n, _ := e.led.Get(ctx, "lifetime", "memories_recorded")
			if n != 1 {
				t.Fatalf("memories_recorded = %d, want 1", n)
			}
		})
	}

	// Near-dup body containing secret must not reinforce existing memory.
	_, _, _, err = e.Record(ctx, NewMemory{
		Kind:  KindLearning,
		Title: "stripe webhook setup",
		Body:  "stripe webhook setup uses signing secret from env " + gh,
	})
	assertNoSecretLeak(t, err, gh)
	rec, err := e.GetByID(ctx, seedID)
	if err != nil || rec.ReinforcementCount != 0 {
		t.Fatalf("reinforcement_count = %d, err = %v; want 0", rec.ReinforcementCount, err)
	}

	// RecordReplacing rejects too without superseding seedID.
	_, _, _, _, err = e.RecordReplacing(ctx, NewMemory{
		Kind:         KindLearning,
		Title:        "replacement",
		Body:         "new body " + gh,
		SupersedesID: seedID,
	})
	assertNoSecretLeak(t, err, gh)
	rec, err = e.GetByID(ctx, seedID)
	if err != nil || rec.Status != "active" {
		t.Fatalf("status = %q, err = %v; want active", rec.Status, err)
	}
}

func TestRateRejectsSecretsWithoutPersisting(t *testing.T) {
	isolateSecretFilterConfig(t, "")
	ctx := context.Background()
	e, st, _ := newTestEngineWithFakeClock(t)

	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "t", Body: "safe memory body"})
	if err != nil {
		t.Fatal(err)
	}
	baseMems := countTableRows(t, st, "memories")
	baseOutbox := countTableRows(t, st, "memory_sync_outbox")

	jwt := "eyJ" + "hbGciOiJIUzM4NCJ9." + "eyJzdWIiOiJhYmNkZWYifQ." + "AbCdEfGhIjKlMnOpQrStUvWxYz012345-"
	passphrase := "Correct Horse Battery Staple 29!"
	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	synthPass := "SyntheticActual" + "Password987!"

	for _, tc := range []struct {
		name   string
		in     RateInput
		secret string
	}{
		{
			name:   "outdated_reason_jwt",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "rotated " + jwt},
			secret: jwt,
		},
		{
			name:   "outdated_reason_jwt_sentence_period",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "The previous token was " + jwt + "."},
			secret: jwt,
		},
		{
			name:   "outdated_reason_basic_auth_non_reserved_example_host",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "https://admin:" + synthPass + "@api.example-business.com/path"},
			secret: synthPass,
		},
		{
			name:   "outdated_reason_conn_str_non_reserved_example_host",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: `connection_string = "postgres://admin:` + synthPass + `@api.example-business.com/app"`},
			secret: synthPass,
		},
		{
			name:   "incorrect_reason_passphrase",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictIncorrect, Reason: `password = "` + passphrase + `"`},
			secret: passphrase,
		},
		{
			name:   "verified_reason_gh",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified, Reason: "checked " + gh},
			secret: gh,
		},
		{
			name:   "noisy_reason_gh",
			in:     RateInput{ID: id, SessionID: "s1", Verdict: VerdictNoisy, Reason: "spam " + gh},
			secret: gh,
		},
		{
			name: "replacement_title",
			in: RateInput{
				ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "stale",
				Replacement: &RateReplacement{Title: gh, Body: "safe"},
			},
			secret: gh,
		},
		{
			name: "replacement_body",
			in: RateInput{
				ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "stale",
				Replacement: &RateReplacement{Title: "safe", Body: "use " + gh},
			},
			secret: gh,
		},
		{
			name: "replacement_tags",
			in: RateInput{
				ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "stale",
				Replacement: &RateReplacement{Title: "safe", Body: "safe", Refs: []Ref{{Type: RefTag, Value: gh}}},
			},
			secret: gh,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.Rate(ctx, tc.in)
			assertNoSecretLeak(t, err, tc.secret)
			if got := countTableRows(t, st, "memory_votes"); got != 0 {
				t.Fatalf("memory_votes count = %d, want 0", got)
			}
			if got := countTableRows(t, st, "memories"); got != baseMems {
				t.Fatalf("memories count = %d, want %d", got, baseMems)
			}
			if got := countTableRows(t, st, "memory_sync_outbox"); got != baseOutbox {
				t.Fatalf("outbox count = %d, want %d", got, baseOutbox)
			}
			rec, err := e.GetByID(ctx, id)
			if err != nil || rec.ActiveDisputeCount != 0 || rec.DisputeReason != "" {
				t.Fatalf("unexpected dispute state: %+v, err=%v", rec, err)
			}
		})
	}
}

func TestAllowlistAllowSecretAndConfigToggle(t *testing.T) {
	cfg := isolateSecretFilterConfig(t, "")
	ctx := context.Background()
	e, _, _ := newTestEngineWithFakeClock(t)

	// Allowlisted values succeed in Record and Rate.
	id, _, _, err := e.Record(ctx, NewMemory{
		Kind:  KindLearning,
		Title: "pm_card_visa REDACTED",
		Body:  "commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904 id 019ea406-9b42-7678-8de3-74ca8cfda043",
		Refs:  []Ref{{Type: RefTag, Value: "<token>"}},
	})
	if err != nil {
		t.Fatalf("allowlisted Record failed: %v", err)
	}
	if _, err := e.Rate(ctx, RateInput{
		ID: id, SessionID: "s1", Verdict: VerdictVerified,
		Reason: "verified against ${API_KEY} and tok_visa",
	}); err != nil {
		t.Fatalf("allowlisted Rate failed: %v", err)
	}

	for _, allowedText := range []string{
		`connection_string = "postgres://` + `user:pass@db.internal/app"`,
		`connection_string = "redis://` + `user:password@cache.internal:6379/0"`,
		"Authorization: Bearer ${MY_API_KEY_SECRET_VALUE}",
	} {
		recID, _, _, err := e.Record(ctx, NewMemory{
			Kind:  KindLearning,
			Title: "allowlisted placeholder",
			Body:  allowedText,
		})
		if err != nil {
			t.Fatalf("allowlisted Record(%q) failed: %v", allowedText, err)
		}
		if _, err := e.Rate(ctx, RateInput{
			ID: recID, SessionID: "s-placeholder", Verdict: VerdictVerified,
			Reason: allowedText,
		}); err != nil {
			t.Fatalf("allowlisted Rate(%q) failed: %v", allowedText, err)
		}
	}

	// AllowSecret permits writes on both Record and Rate.
	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	id2, _, _, err := e.Record(ctx, NewMemory{
		Kind:        KindLearning,
		Title:       "override",
		Body:        "allowed " + gh,
		AllowSecret: true,
	})
	if err != nil {
		t.Fatalf("AllowSecret Record failed: %v", err)
	}
	if _, err := e.Rate(ctx, RateInput{
		ID: id2, SessionID: "s1", Verdict: VerdictOutdated, Reason: "reason " + gh, AllowSecret: true,
	}); err != nil {
		t.Fatalf("AllowSecret Rate failed: %v", err)
	}

	// Disabling secret-filter in config disables gating; re-enabling restores it.
	if err := os.WriteFile(cfg, []byte("secret-filter = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "disabled", Body: "allowed while off " + gh,
	}); err != nil {
		t.Fatalf("Record with secret-filter=false failed: %v", err)
	}

	if err := os.WriteFile(cfg, []byte("secret-filter = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "reenabled", Body: "blocked again " + gh,
	})
	assertNoSecretLeak(t, err, gh)
}

func TestSyncApplyAndImportMemoryBypassSecretFilter(t *testing.T) {
	isolateSecretFilterConfig(t, "")
	ctx := context.Background()
	e, _, _ := newTestEngineWithFakeClock(t)

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"

	outcome, _, err := e.SyncApply(ctx, syncwire.Record{
		ID:        "sync-secret-1",
		Kind:      "learning",
		Title:     "synced",
		Body:      "historical " + gh,
		Extra:     map[string]any{"root_cause": gh},
		Status:    "active",
		CreatedAt: 100,
		UpdatedAt: 100,
		Votes: []syncwire.Vote{
			{SessionID: "s1", Verdict: "outdated", Reason: "disputed " + gh, At: 150},
		},
	})
	if err != nil || outcome != SyncInserted {
		t.Fatalf("SyncApply outcome=%v err=%v", outcome, err)
	}

	impOut, _, err := e.ImportMemory(ctx, ImportMemory{
		ID:        "import-secret-1",
		Kind:      KindDecision,
		Title:     "imported",
		Body:      "snapshot import bypasses write-time secret filter " + gh,
		CreatedAt: 200,
	})
	if err != nil || impOut != ImportInserted {
		t.Fatalf("ImportMemory outcome=%v err=%v", impOut, err)
	}
}
