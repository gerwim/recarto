package graph

import (
	"slices"
	"testing"
)

func TestNumberedConcepts(t *testing.T) {
	for text, want := range map[string][]string{
		"How does the server handle IPv4 packets?": {"server", "handle", "ipv4", "packets"},
		"Where does x86 dispatch a syscall?":       {"x86", "dispatch", "syscall"},
		"How are 3D images sent to S3?":            {"3d", "images", "sent", "s3"},
	} {
		if words := parseConcept(text).words; !slices.Equal(words, want) {
			t.Errorf("%q => %q, want %q", text, words, want)
		}
	}
}

func TestNumberedTermsInSearch(t *testing.T) {
	for _, mode := range []string{"0", "fast", ""} {
		t.Run("semantic="+mode, func(t *testing.T) {
			t.Setenv("RECARTO_SEMANTIC", mode)
			e, wt := indexedWorktree(t, map[string][]byte{
				"net.rs":           []byte("pub fn forward_ipv4_packet() {}\npub fn forward_ipv6_packet() {}\n"),
				"upload.go":        []byte("package storage\nfunc uploadS2Object() {}\nfunc uploadS3Object() {}\n"),
				"x86/entries.py":   []byte("def dispatch_syscall():\n    pass\n"),
				"arm64/entries.py": []byte("def dispatch_syscall():\n    pass\n"),
				"handlers.ts":      []byte("// Process HTTP2 responses.\nexport function older() {}\n// Process HTTP3 responses.\nexport function newer() {}\n"),
			})
			for _, tt := range []struct{ text, path, symbol string }{
				{"How does the server forward IPv6 packets?", "net.rs", "forward_ipv6_packet"},
				{"Where does x86 dispatch a syscall?", "x86/entries.py", "dispatch_syscall"},
				{"Where does arm64 dispatch a syscall?", "arm64/entries.py", "dispatch_syscall"},
				{"How do we upload an object to S3?", "upload.go", "uploadS3Object"},
				{"How does the client process HTTP3 responses?", "handlers.ts", "newer"},
			} {
				got, err := e.Search(t.Context(), wt, tt.text, "", "", 5)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) == 0 {
					t.Errorf("%q got no result", tt.text)
					continue
				}
				if got[0].Name != tt.symbol || got[0].Path != tt.path {
					t.Errorf("%q got %s %s, want %s %s", tt.text, got[0].Path, got[0].Name, tt.path, tt.symbol)
				}
			}
		})
	}
}

func TestNumberedTermsInSource(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{"data.ts": []byte("function wrong() { archive.upload(bucket.s2); }\nfunction right() { archive.upload(bucket.s3); }")})
	got, err := e.Search(t.Context(), wt, "How does the archive upload to S3?", "", "", 5)
	if err != nil || len(got) != 1 || got[0].Name != "right" {
		t.Fatalf("expected a single body covering all three terms, got %+v %v", got, err)
	}
}

func TestNumberedTermsUpgrade(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"main.go":      []byte("package service\nfunc ReadIPv4Packet() { send() }\nfunc send() {}"),
		"decoder.py":   []byte("def decode():\n    \"\"\"Consume an HTTP2 stream.\"\"\"\n    pass\n"),
		"x86/entry.rs": []byte("pub fn handle() {}"),
		"ops.c":        []byte("void run() {\n  put(s3);\n}\n"),
		"plain.go":     []byte("package sibling\nfunc Plain() { return }"),
	})
	ctx := t.Context()
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	// Simulate the old split terms and an outstanding parser check. A
	// source-only change must leave our callers, nodes and journal alone.
	if _, err := e.st.DB.Exec(`UPDATE files SET refresh_terms=2, reparse=(path='ops.c')*2;
 UPDATE nodes_fts SET name='read i pv 4 packet' WHERE node_id IN (SELECT id FROM nodes WHERE name='ReadIPv4Packet');
 UPDATE nodes_fts_stem SET documentation='consume an http stream' WHERE node_id IN (SELECT id FROM nodes WHERE name='decode');
 UPDATE nodes_fts_stem SET location='86 entry' WHERE node_id IN (SELECT id FROM nodes WHERE name='handle');
 UPDATE files SET source_rowid=NULL WHERE path='ops.c';
 CREATE TRIGGER unchanged_node BEFORE UPDATE ON nodes BEGIN SELECT RAISE(ABORT,'rewrote node'); END;
 CREATE TRIGGER kept_node BEFORE DELETE ON nodes BEGIN SELECT RAISE(ABORT,'removed node'); END;
 CREATE TRIGGER kept_edge BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'removed edge'); END;
 CREATE TRIGGER plain_file BEFORE UPDATE OF source_rowid ON files WHEN old.path='plain.go' BEGIN SELECT RAISE(ABORT,'replaced unrelated file'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM files WHERE refresh_terms OR reparse OR source_rowid IS NULL`:    0,
		`SELECT count(*) FROM nodes_fts WHERE nodes_fts MATCH 'name:ipv4'`:                     1,
		`SELECT count(*) FROM nodes_fts_stem WHERE nodes_fts_stem MATCH 'documentation:http2'`: 1,
		`SELECT count(*) FROM nodes_fts_stem WHERE nodes_fts_stem MATCH 'documentation:http'`:  1,
		`SELECT count(*) FROM nodes_fts_stem WHERE nodes_fts_stem MATCH 'location:x86'`:        1,
		`SELECT count(*) FROM graph_deltas`:                                                    0,
		`SELECT count(*) FROM source_fts`:                                                      5,
	} {
		var got int
		if err := e.st.DB.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: got %d want %d, %v", query, got, want, err)
		}
	}
	var got int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM source_fts WHERE source_fts MATCH ?`, sourceWordQuery("s3")).Scan(&got); err != nil || got != 1 {
		t.Errorf("s3 files = %d, %v", got, err)
	}
}
