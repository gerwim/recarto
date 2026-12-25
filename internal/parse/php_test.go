package parse

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestPHPImportScopes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	src := `<?php
 namespace First;
 use Vendor\Core\{Base as ParentClass, Log, More as Nest, function run as Log, const Marker as Nest};
 use function Helpers\read;
 use const Config\Tag;
 #[Nest\Marker]
 class Sample extends PARENTCLASS implements Log {
     use Nest\Values, \Other\Offset;
     function get() { $this->fetch(); }
 }
 namespace Second;
 class Local extends ParentClass {}
 class Relative extends namespace\Log {}
 use Letters\One as Ä;
 class Lowercase extends ä {}
 class Uppercase extends Ä {}
 `
	got, err := r.ParseFile("php", "types.php", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	type reference struct{ name, syntax, target string }
	var refs []reference
	for _, edge := range got.Edges {
		if !strings.HasPrefix(src[edge.StartByte:], edge.DstName) {
			t.Errorf("wrong position for %q at %d", edge.DstName, edge.StartByte)
		}
		refs = append(refs, reference{edge.DstName, edge.Syntax, edge.Recv})
	}
	want := []reference{
		{"Base", "php_type", "Vendor.Core.Base"},
		{"Log", "php_type", "Vendor.Core.Log"},
		{"More", "php_type", "Vendor.Core.More"},
		{"run", "php_function", "Vendor.Core.run"},
		{"Marker", "php_const", "Vendor.Core.Marker"},
		{"read", "php_function", "Helpers.read"},
		{"Tag", "php_const", "Config.Tag"},
		{"Marker", "php_type", "Vendor.Core.More.Marker"},
		{"PARENTCLASS", "php_type", "Vendor.Core.Base"},
		{"Log", "php_type", "Vendor.Core.Log"},
		{"Values", "php_trait", "Vendor.Core.More.Values"},
		{"Offset", "php_trait", "Other.Offset"},
		{"fetch", "", "this"},
		{"ParentClass", "php_type", "Second.ParentClass"},
		{"Log", "php_type", "Second.Log"},
		{"One", "php_type", "Letters.One"},
		{"ä", "php_type", "Second.ä"},
		{"Ä", "php_type", "Letters.One"},
	}
	if !slices.Equal(refs, want) {
		t.Fatalf("references\ngot  %v\nwant %v", refs, want)
	}
}

// A hook can index an incomplete import or type. Preserve the reference
// spelling and position even when the surrounding syntax needs recovery.
func FuzzPHPReferences(f *testing.F) {
	for _, src := range []string{
		"<?php namespace A; use Api\\{X as T,Y}; class C extends T implements Y { use Z; }",
		"<?php use A\\B; #[B] final class C { function f(?B $x){ $x?->get(); }}",
		"<?php namespace A { use \\B\\T; } namespace { class C extends namespace\\T {} }",
		"<?php namespace Å; use function A\\B; use const C\\F; class Été extends \\Ä {}",
		"<?php namespace X; use X\\{ Foo as F, function ",
		"<?php namespace { use X\\Y; #[Z( class T extends \\ { use ",
		"<?php class X { protected ?\\App\\T $p; public function f(){ $this->p?->m( ; ",
	} {
		f.Add([]byte(src))
	}
	r, err := NewRegistry()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(r.Close)
	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 16<<10 {
			t.Skip()
		}
		res, err := r.ParseFile("php", "sample.php", src)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range res.Edges {
			if e.DstName == "" || e.StartByte >= uint(len(src)) ||
				!bytes.HasPrefix(src[e.StartByte:], []byte(e.DstName)) ||
				e.Line != uint(1+bytes.Count(src[:e.StartByte], []byte{'\n'})) {
				t.Fatalf("invalid reference %+v", e)
			}
		}
	})
}
