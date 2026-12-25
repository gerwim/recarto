package mcp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestTaskChecksGitDuringLookup(t *testing.T) {
	clearRecartoEnv(t)
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	wt := t.TempDir()
	initGitRepo(t, wt, "OldDelivery")
	a, err := app.Open(app.Config{CWD: wt})
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, a)
	lookup := func(name string, found bool) {
		t.Helper()
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Where is `" + name + "` defined?", Evidence: "auto_v1"})
		if err != nil {
			t.Fatal(err)
		}
		if found && (len(out.Symbols) != 1 || out.Symbols[0].Symbol != name) || !found && len(out.Symbols) > 0 {
			t.Fatalf("%s found=%t: %+v", name, found, out)
		}
	}
	lookup("OldDelivery", true)
	lookup("OldDelivery", true)
	if err := os.WriteFile(filepath.Join(wt, "main.go"), []byte("package main\n\nfunc UpdatedDelivery() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lookup("OldDelivery", false)
	lookup("UpdatedDelivery", true)
	if err := os.WriteFile(filepath.Join(wt, "optional.go"), []byte("package main\n\nfunc ExtraDelivery() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lookup("ExtraDelivery", true)
	if err := os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("optional.go\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lookup("ExtraDelivery", false)
}
