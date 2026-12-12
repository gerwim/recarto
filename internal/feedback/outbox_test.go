package feedback

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/cache"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/syncwire"
)

func TestValidSignalType(t *testing.T) {
	for _, valid := range []string{"error", "quality", "friction", "gap"} {
		if !ValidSignalType(valid) {
			t.Errorf("ValidSignalType(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "bug", "ERROR", "other"} {
		if ValidSignalType(invalid) {
			t.Errorf("ValidSignalType(%q) = true, want false", invalid)
		}
	}
}

func TestOpenExistingDoesNotCreateStore(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	b, err := OpenExisting(clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	if b != nil {
		_ = b.Close()
		t.Fatal("expected nil bundle when store does not exist")
	}
	path, err := cache.StorePath(StoreID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected store file to remain absent, stat err = %v", err)
	}
}

func TestNormalizeDestination(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://Sync.Example.COM///", "https://sync.example.com"},
		{"  HTTP://Localhost:8080/api/  ", "http://localhost:8080/api"},
		{"https://sync.example.com", "https://sync.example.com"},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := NormalizeDestination(tc.in); got != tc.want {
			t.Errorf("NormalizeDestination(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOutboxEnqueuePendingDeleteAndDestinationIsolation(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	b, err := Open(clk)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })

	ctx := context.Background()
	occ1 := syncwire.IssueOccurrence{OccurrenceID: "occ-b", SignalType: "error", Title: "second", Detail: "d2", ReportedAt: 200}
	occ2 := syncwire.IssueOccurrence{OccurrenceID: "occ-a", SignalType: "gap", Title: "first", Detail: "d1", ReportedAt: 100}
	occOther := syncwire.IssueOccurrence{OccurrenceID: "occ-other", SignalType: "friction", Title: "other", Detail: "d3", ReportedAt: 50}

	if err := b.EnqueueDelivery(ctx, "https://SyncA.example/", occ1); err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(ctx, "https://synca.example", occ2); err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(ctx, "https://syncb.example", occOther); err != nil {
		t.Fatal(err)
	}

	gotA, err := b.PendingDeliveries(ctx, "HTTPS://SYNCA.EXAMPLE///")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotA) != 2 || gotA[0].OccurrenceID != "occ-a" || gotA[1].OccurrenceID != "occ-b" {
		t.Fatalf("pending for syncA = %+v, want [occ-a, occ-b]", gotA)
	}

	gotB, err := b.PendingDeliveries(ctx, "https://syncb.example")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotB) != 1 || gotB[0].OccurrenceID != "occ-other" {
		t.Fatalf("pending for syncB = %+v, want [occ-other]", gotB)
	}

	if err := b.DeletePending(ctx, "occ-a"); err != nil {
		t.Fatal(err)
	}
	gotA, err = b.PendingDeliveries(ctx, "https://synca.example")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotA) != 1 || gotA[0].OccurrenceID != "occ-b" {
		t.Fatalf("after delete pending for syncA = %+v, want [occ-b]", gotA)
	}
}
