package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewSyncServerFromEnv(t *testing.T) {
	t.Run("missing sync key fails", func(t *testing.T) {
		t.Setenv("RECARTO_SERVER_KEY", "")
		t.Setenv("RECARTO_SERVER_TRIAGE_KEY", "")
		var out bytes.Buffer
		if _, err := newSyncServerFromEnv(t.TempDir(), &out); err == nil {
			t.Fatal("expected error when RECARTO_SERVER_KEY is unset")
		}
	})

	cases := []struct {
		name        string
		syncKey     string
		triageKey   string
		wantEnabled bool
		wantWarn    bool
	}{
		{name: "unset triage key", syncKey: "sync-secret", triageKey: "", wantEnabled: false, wantWarn: false},
		{name: "blank triage key", syncKey: "sync-secret", triageKey: "   \t ", wantEnabled: false, wantWarn: true},
		{name: "equal to sync key", syncKey: "sync-secret", triageKey: "sync-secret", wantEnabled: false, wantWarn: true},
		{name: "distinct triage key", syncKey: "sync-secret", triageKey: "maintainer-secret", wantEnabled: true, wantWarn: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RECARTO_SERVER_KEY", tc.syncKey)
			t.Setenv("RECARTO_SERVER_TRIAGE_KEY", tc.triageKey)
			var out bytes.Buffer
			srv, err := newSyncServerFromEnv(t.TempDir(), &out)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			t.Cleanup(func() {
				if err := srv.Close(); err != nil {
					t.Errorf("close server: %v", err)
				}
			})

			if srv.TriageEnabled() != tc.wantEnabled {
				t.Fatalf("TriageEnabled() = %v, want %v", srv.TriageEnabled(), tc.wantEnabled)
			}
			msg := out.String()
			if tc.wantWarn && !strings.Contains(msg, "warning") {
				t.Fatalf("expected warning in output, got %q", msg)
			}
			if !tc.wantWarn && msg != "" {
				t.Fatalf("expected no warning, got %q", msg)
			}
			if strings.Contains(msg, tc.syncKey) || (strings.TrimSpace(tc.triageKey) != "" && strings.Contains(msg, tc.triageKey)) {
				t.Fatalf("warning leaked secret token: %q", msg)
			}
		})
	}
}
