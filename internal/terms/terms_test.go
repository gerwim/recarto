package terms

import (
	"slices"
	"testing"
)

func TestWordBoundariesAndByteOffsets(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{"APIResponseV2.HTTPServer5ID", []string{"API", "Response", "V", "2", "HTTP", "Server", "5", "ID"}},
		{"lookupIDs, URLs/SDKs. XMLIsReady", []string{"lookup", "IDs", "URLs", "SDKs", "XML", "Is", "Ready"}},
		{"déjàVu2\u2003Straße_Überprüfen", []string{"déjà", "Vu", "2", "Straße", "Überprüfen"}},
		{" .foo() → foo() + fooBar /bar.xml", []string{"foo", "foo", "foo", "Bar", "bar", "xml"}},
		{"🦀 Rust::parse_u32.中文12編號", []string{"Rust", "parse", "u", "32", "中文", "12", "編號"}},
		{"\xffxA", []string{"x", "A"}},
	} {
		var got []string
		end := 0
		for start, word := range Words(tc.raw) {
			if start < end || tc.raw[start:start+len(word)] != word {
				t.Fatalf("%q: wrong offset %d for %q", tc.raw, start, word)
			}
			end = start + len(word)
			got = append(got, word)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("Words(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSingularAcronym(t *testing.T) {
	for word, want := range map[string]string{
		"IDs": "ID", "CPUs": "CPU", "APIs": "API", "URLs": "URL",
		"status": "status", "CSS": "CSS", "Args": "Args", "Os": "Os", "És": "És", "ÉUs": "ÉU",
	} {
		if got := SingularAcronym(word); got != want {
			t.Errorf("SingularAcronym(%q) = %q, want %q", word, got, want)
		}
	}
}

func TestCamelKeepsOriginalSpelling(t *testing.T) {
	raw := "HTTPClientID2Go"
	var got []string
	for offset, piece := range Camel(raw) {
		if raw[offset:offset+len(piece)] != piece {
			t.Errorf("%q at %d", piece, offset)
		}
		got = append(got, piece)
	}
	if want := []string{"HTTP", "Client", "ID", "2", "Go"}; !slices.Equal(got, want) {
		t.Errorf("Camel(%q) = %q", raw, got)
	}
}

func TestStopEarly(t *testing.T) {
	for i, s := range Words("x longDocumentHTTP") {
		if i != 0 || s != "x" {
			t.Fatal("did not return first part")
		}
		break
	}
}

func TestFold(t *testing.T) {
	if got := Fold("Résumé İ"); got != "resume i" {
		t.Fatalf("Fold = %q, want %q", got, "resume i")
	}
}

func TestIdentifierChain(t *testing.T) {
	for _, name := range []string{"a", "Calc.sum_2", "V2.Handler", "Écran._données", "_hello", "处理.收据"} {
		if !IdentifierChain(name) {
			t.Errorf("rejected %q", name)
		}
	}
	for _, name := range []string{"", "_", "404", "item.2nd", ".one", "two.", "v2..x", "_/x", "foo-bar", "a:b", "hello world", "fn()"} {
		if IdentifierChain(name) {
			t.Errorf("accepted %q", name)
		}
	}
}
