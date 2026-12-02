package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/secretfilter"
)

func assertCLIRejected(t *testing.T, err error, secret string) {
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

func TestConfigListEnableDisableSecretFilter(t *testing.T) {
	useConfig(t, "")

	var out bytes.Buffer
	if err := Config(&out, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	list := out.String()
	if !strings.Contains(list, "Memory store") || !strings.Contains(list, "secret-filter") {
		t.Fatalf("config list missing secret-filter under Memory store:\n%s", list)
	}
	for _, line := range strings.Split(list, "\n") {
		if strings.Contains(line, "secret-filter") && !strings.Contains(line, "on") {
			t.Fatalf("secret-filter line = %q, want on by default", line)
		}
	}

	out.Reset()
	if err := Config(&out, []string{"disable", "secret-filter"}); err != nil {
		t.Fatal(err)
	}
	if memory.SecretFilterEnabled() {
		t.Fatal("expected SecretFilterEnabled() == false after disable")
	}

	out.Reset()
	if err := Config(&out, []string{"enable", "secret-filter"}); err != nil {
		t.Fatal(err)
	}
	if !memory.SecretFilterEnabled() {
		t.Fatal("expected SecretFilterEnabled() == true after enable")
	}
}

func TestCLIRememberBugAndRateSecretFilterAndAllowSecret(t *testing.T) {
	useConfig(t, "")
	a := newTestApp(t, "main")
	ctx := context.Background()

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	passphrase := "Correct Horse Battery Staple 29!"

	// recarto remember rejects by default, succeeds with --allow-secret.
	err := Remember(ctx, a, &bytes.Buffer{}, []string{
		"learning", "--title", "t", "--body", "secret " + gh,
	})
	assertCLIRejected(t, err, gh)
	if recs, err := a.Engine.List(ctx, memory.ListFilter{}); err != nil || len(recs) != 0 {
		t.Fatalf("remember wrote %d rows on rejection", len(recs))
	}

	var out bytes.Buffer
	if err := Remember(ctx, a, &out, []string{
		"learning", "--title", "t", "--body", "secret " + gh, "--allow-secret",
	}); err != nil {
		t.Fatalf("remember --allow-secret failed: %v", err)
	}

	// recarto bug add rejects in --cause / --root-cause and --tags, succeeds with --allow-secret.
	for _, args := range [][]string{
		{"add", "--error", "boom", "--cause", "leaked " + gh},
		{"add", "--error", "boom", "--root-cause", "leaked " + gh},
		{"add", "--error", "boom", "--tags", gh},
	} {
		err := Bug(ctx, a, &bytes.Buffer{}, args)
		assertCLIRejected(t, err, gh)
	}
	if err := Bug(ctx, a, &bytes.Buffer{}, []string{
		"add", "--error", "boom", "--root-cause", "leaked " + gh, "--allow-secret",
	}); err != nil {
		t.Fatalf("bug add --allow-secret failed: %v", err)
	}

	// recarto memory rate --reason rejects on dispute and verified/noisy, in any flag position,
	// and succeeds with --allow-secret.
	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "target", Body: "safe target memory", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"rate", id, "outdated", "--reason", `password = "` + passphrase + `"`},
		{"rate", id, "verified", "--reason", "token " + gh},
		{"rate", "--reason", "noisy " + gh, id, "noisy"},
	} {
		err := Memory(ctx, a, &bytes.Buffer{}, args)
		assertCLIRejected(t, err, gh)
	}
	rec, err := a.Engine.GetByID(ctx, id)
	if err != nil || rec.UpvoteCount != 0 || rec.NoiseCount != 0 || rec.ActiveDisputeCount != 0 {
		t.Fatalf("rate persisted vote on rejection: %+v, err=%v", rec, err)
	}

	if err := Memory(ctx, a, &bytes.Buffer{}, []string{
		"rate", "--allow-secret", id, "outdated", "--reason", `password = "` + passphrase + `"`,
	}); err != nil {
		t.Fatalf("memory rate --allow-secret failed: %v", err)
	}
}

func TestCLISnapshotImportBypassesSecretFilter(t *testing.T) {
	useConfig(t, "")
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	ctx := context.Background()

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	snapPath := filepath.Join(a.Git.Worktree, ".recarto", "memory.jsonl")
	if err := os.MkdirAll(filepath.Dir(snapPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"id":"019ea406-9b42-7678-8de3-74ca8cfda043","kind":"learning","title":"snap","body":"historical ` + gh + `","created_at":100,"updated_at":100}` + "\n"
	if err := os.WriteFile(snapPath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Snapshot(ctx, a, &out, []string{"import"}); err != nil {
		t.Fatalf("snapshot import failed: %v", err)
	}
	recs, err := a.Engine.List(ctx, memory.ListFilter{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("imported recs = %d, err = %v; want 1", len(recs), err)
	}
}
