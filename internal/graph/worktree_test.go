package graph

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeReadsOnlyRegularFilesAndReusesStorage(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("x", 70000)
	writeFile(t, dir, "nested/long.go", body)
	writeFile(t, dir, "short.go", "short")
	for name, open := range map[string]func(string) (worktreeFiles, error){
		"default": openWorktree, "portable": openPortableWorktree,
	} {
		t.Run(name, func(t *testing.T) {
			root, err := open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			var buf bytes.Buffer
			for _, tc := range []struct{ path, want string }{
				{"nested/long.go", body}, {"short.go", "short"},
			} {
				got, err := readRegular(root, tc.path, &buf)
				if err != nil || string(got) != tc.want {
					t.Fatalf("read(%q) length=%d, %v", tc.path, len(got), err)
				}
			}
			for _, path := range []string{"nested", "../short.go", "nested/../short.go", filepath.Join(dir, "short.go")} {
				if _, err := readRegular(root, path, &buf); err == nil {
					t.Errorf("accepted %q", path)
				}
			}
			parent := "alias-" + name
			if err := os.Symlink("nested", filepath.Join(dir, parent)); err == nil {
				if _, err := readRegular(root, parent+"/long.go", &buf); err == nil {
					t.Errorf("read source through linked directory %q", parent)
				}
			}
			link := "link-" + name + ".go"
			if err := os.Symlink("short.go", filepath.Join(dir, link)); err == nil {
				if _, err := readRegular(root, link, &buf); err == nil {
					t.Errorf("read link %q", link)
				}
			}
		})
	}
}
