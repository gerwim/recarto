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

func TestNumberedSearchTerms(t *testing.T) {
	for _, tt := range []struct {
		text         string
		query, index []string
	}{
		{"parseIPv4Header/IPv6.Unmarshal", []string{"parse", "IPv4", "Header", "IPv6", "Unmarshal"}, []string{"parse", "IPv", "IPv4", "Header", "IPv", "IPv6", "Unmarshal"}},
		{"x86_64/foo_u32.go", []string{"x86", "64", "foo", "u32", "go"}, nil},
		{"loadS3Bucket(S3Client)", []string{"load", "S3", "Bucket", "S3", "Client"}, nil},
		{"OAuth2Server HTTP2Client", []string{"OAuth2", "Server", "HTTP2", "Client"}, []string{"OAuth", "OAuth2", "Server", "HTTP", "HTTP2", "Client"}},
		{"render3DModel enable2FA", []string{"render", "3D", "Model", "enable", "2FA"}, nil},
		{"K8s 3DModel i18n 2FA P2P", []string{"K8s", "3D", "Model", "i18n", "2FA", "P2P"}, nil},
		{"HTTPServer 404.18 URL IDs", []string{"HTTP", "Server", "404", "18", "URL", "IDs"}, nil},
		{"🦀 caféV2V2Client", []string{"café", "V2", "V2", "Client"}, nil},
	} {
		check := func(iter func(func(int, string) bool), want []string) {
			t.Helper()
			var got []string
			for i, w := range iter {
				if tt.text[i:i+len(w)] != w {
					t.Errorf("%q at %d in %q", w, i, tt.text)
				}
				got = append(got, w)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%q got %q want %q", tt.text, got, want)
			}
		}
		check(CodeWords(tt.text), tt.query)
		if tt.index == nil {
			tt.index = tt.query
		}
		check(IndexWords(tt.text), tt.index)
	}
	for i, w := range IndexWords("UTF8Parser") {
		if i != 0 || w != "UTF" {
			t.Fatal(i, w)
		}
		break
	}
}
