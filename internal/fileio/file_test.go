package fileio

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func rootForTest(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

func TestReplacePreservesPriorFileOnFailure(t *testing.T) {
	writeFailure := errors.New("output failed")
	for _, test := range []string{"write", "close", "cancel", "concurrent edit", "removed"} {
		t.Run(test, func(t *testing.T) {
			root := rootForTest(t)
			if err := root.WriteFile("previous", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "original"
			_, err := Replace(ctx, root, "previous", func(w io.Writer) error {
				if _, err := io.WriteString(w, "partial"); err != nil {
					return err
				}
				switch test {
				case "write":
					return writeFailure
				case "close":
					return w.(*os.File).Close()
				case "cancel":
					cancel()
				case "concurrent edit":
					want = "someone else's output"
					return root.WriteFile("previous", []byte(want), 0600)
				case "removed":
					return root.Remove("previous")
				}
				return nil
			})
			if err == nil {
				t.Fatal("failed export unexpectedly succeeded")
			}
			if test == "write" && !errors.Is(err, writeFailure) {
				t.Fatalf("write error: %v", err)
			}
			if test == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}
			data, err := root.ReadFile("previous")
			if test == "removed" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("recreated deleted file: %q, %v", data, err)
				}
			} else if err != nil || string(data) != want {
				t.Fatalf("destination contains %q, %v", data, err)
			}
			files, err := os.ReadDir(root.Name())
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if f.Name() != "previous" {
					t.Errorf("temporary file left behind: %s", f.Name())
				}
			}
		})
	}
}

func TestReplaceIsPrivateAndVerifiesReopens(t *testing.T) {
	root := rootForTest(t)
	write := func(w io.Writer) error { _, err := io.WriteString(w, "success"); return err }
	info, err := Replace(t.Context(), root, "note", write)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("unexpected permissions %v", info.Mode())
	}
	f, err := OpenRegular(root, "note", info)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Replace(t.Context(), root, "note", write); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenRegular(root, "note", info); err == nil {
		_ = f.Close()
		t.Fatal("accepted a different file for upload")
	}
}

func TestReplaceRequiresRegularBasename(t *testing.T) {
	root := rootForTest(t)
	if err := root.Mkdir("dir", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dir", "dir/child", "../outside", "."} {
		if _, err := Replace(t.Context(), root, name, func(io.Writer) error {
			t.Fatalf("attempted write to %q", name)
			return nil
		}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestOpenPathRetainsWorktreeAndChecksParents(t *testing.T) {
	root := rootForTest(t)
	name := filepath.FromSlash("a/b/c/note")
	if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", "..", "a", "missing/entry", "a/../a/b/c/note"} {
		if f, _, err := OpenPath(root, filepath.FromSlash(path)); err == nil {
			_ = f.Close()
			t.Errorf("opened %q", path)
		}
	}
	for _, path := range []string{".", "..", "a/b"} {
		if sub, err := OpenChild(root, filepath.FromSlash(path)); err == nil {
			_ = sub.Close()
			t.Errorf("opened %q as a single child", path)
		}
	}
	f, info, err := OpenPath(root, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	if err != nil || string(got) != "hello" || info.Size() != 5 {
		t.Errorf("read %q, size %d, error %v", got, info.Size(), err)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	if _, err := root.Stat(name); err != nil {
		t.Errorf("root no longer usable: %v", err)
	}
}
