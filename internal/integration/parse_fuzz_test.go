package integration

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/parse/grammar"
)

// Indexing can race with a save. Even incomplete source must produce usable
// byte ranges, including scripts nested inside a component. Seed all fixture
// languages so a normal test run also exercises their truncated forms.
func FuzzParseFile(f *testing.F) {
	reg, err := parse.NewRegistry()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(reg.Close)
	err = filepath.WalkDir("testdata", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if _, ok := grammar.ForPath(path); !ok {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f.Add(filepath.Base(path), src)
		f.Add(filepath.Base(path), src[:len(src)/2])
		return nil
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, name string, src []byte) {
		lang, ok := grammar.ForPath(name)
		if !ok || len(src) > 64*1024 {
			t.Skip()
		}
		result, err := reg.ParseFile(lang, name, src)
		if err != nil {
			t.Fatalf("parse %s: %v", lang, err)
		}
		end := uint(len(src))
		for _, s := range result.Symbols {
			if s.Name == "" || s.StartByte > s.NameByte || s.NameByte >= s.EndByte || s.EndByte > end ||
				s.StartLine < 1 || s.NameLine < s.StartLine || s.NameLine > s.EndLine ||
				s.LocalStart > s.LocalEnd || s.LocalEnd > end {
				t.Fatalf("%s symbol out of range (size %d): %+v", lang, end, s)
			}
		}
		for _, e := range result.Edges {
			if e.DstName == "" || e.StartByte >= end || e.Line < 1 {
				t.Fatalf("%s edge out of range (size %d): %+v", lang, end, e)
			}
		}
		for _, b := range result.Bindings {
			if b.Name == "" || b.TypeName == "" || b.StartByte >= end || b.ScopeEnd > end {
				t.Fatalf("%s binding out of range (size %d): %+v", lang, end, b)
			}
		}
	})
}
