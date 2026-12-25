package embedding

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	wantMatrixSHA = "e3f80724dc781e1289da97bb1ce95e7c3a55f34adc8deb8328a6d2d9c996e7f5"
	wantVocabSHA  = "1394523a67ddd404a825428018c0582a6998bcfa044ecbcbf1f4d71adb94c61c"
)

func TestEmbedConcurrent(t *testing.T) {
	m := Default()
	if m != Default() {
		t.Fatal("Default returned different model pointers")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := m.Embed("concurrent WAL writers report SQLITE_BUSY"); len(got) != modelDim {
				t.Errorf("Embed returned %d dimensions, want %d", len(got), modelDim)
			}
		}()
	}
	wg.Wait()
}

func TestParityWithReference(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Text string    `json:"text"`
			IDs  []int32   `json:"ids"`
			Vec  []float32 `json:"vec"`
		} `json:"cases"`
	}
	b, err := os.ReadFile("testdata/parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	m := Default()
	m.load()
	for i, c := range fixture.Cases {
		if got := m.tokenizer.Encode(c.Text, 2048, -1); !slices.Equal(got, c.IDs) {
			t.Errorf("case %d token IDs differ\n got: %v\nwant: %v", i, got, c.IDs)
		}
		got := Default().Embed(c.Text)
		if len(c.Vec) == 0 {
			if got != nil {
				t.Errorf("case %d Embed = %v, want nil", i, got)
			}
			continue
		}
		if cosine(got, c.Vec) < 0.999 {
			t.Errorf("case %d cosine = %.6f, want >= 0.999", i, cosine(got, c.Vec))
		}
	}
}

func TestAssetIntegrity(t *testing.T) {
	if string(matrixAsset[:8]) != "RCEMB1\x00\x00" || binary.LittleEndian.Uint32(matrixAsset[8:12]) != modelRows || binary.LittleEndian.Uint32(matrixAsset[12:16]) != modelDim {
		t.Fatalf("invalid asset header")
	}
	wantLen := 16 + modelRows*4 + modelRows*modelDim
	if len(matrixAsset) != wantLen {
		t.Fatalf("matrix length = %d, want %d", len(matrixAsset), wantLen)
	}
	if got := sha256Hex(matrixAsset); got != wantMatrixSHA {
		t.Fatalf("matrix sha256 = %s, want %s", got, wantMatrixSHA)
	}
	if got := sha256Hex(vocabAsset); got != wantVocabSHA {
		t.Fatalf("vocabulary sha256 = %s, want %s", got, wantVocabSHA)
	}
	count := 0
	for _, b := range vocabAsset {
		if b == '\n' {
			count++
		}
	}
	if count != modelRows {
		t.Fatalf("vocab line count = %d, want %d", count, modelRows)
	}
}

func TestEmbedNormalizedAndDeterministic(t *testing.T) {
	a := Default().Embed("Résumé SQLITE_BUSY concurrent writers")
	b := Default().Embed("Résumé SQLITE_BUSY concurrent writers")
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same input produced different vectors")
	}
	var norm2 float64
	for _, x := range a {
		norm2 += float64(x) * float64(x)
	}
	if math.Abs(math.Sqrt(norm2)-1) > 1e-5 {
		t.Fatalf("vector norm = %.8f, want 1", math.Sqrt(norm2))
	}
}

func BenchmarkEmbedQuery(b *testing.B) {
	m := Default()
	query := "Why do concurrent SQLite writers report SQLITE_BUSY?"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Embed(query)
	}
}

func BenchmarkEmbedDoc(b *testing.B) {
	m := Default()
	doc := strings.Repeat("This memory covers semantic recall, SQLite writers, and lexical ranking. ", 22)
	b.SetBytes(int64(len(doc)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Embed(doc)
	}
}

func BenchmarkFirstUse(b *testing.B) {
	for i := 0; i < b.N; i++ {
		(&Model{}).Embed("concurrent SQLite writers report a database lock")
	}
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, aa, bb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		aa += float64(a[i]) * float64(a[i])
		bb += float64(b[i]) * float64(b[i])
	}
	return dot / math.Sqrt(aa*bb)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestBufferReusesOnlyTemporaryVectors(t *testing.T) {
	m := Default()
	const phrase = "The scheduled worker is retrying confirmation emails."
	owned := m.Embed(phrase)
	want := slices.Clone(owned)
	var buf Buffer
	var first *float32
	for _, text := range []string{phrase, "x", "", "Résumé SQL_ERRORS", strings.Repeat("retry ", 3000), phrase} {
		got := buf.Embed(m, text)
		if !slices.Equal(got, m.Embed(text)) {
			t.Fatalf("reused vector disagrees for input of length %d", len(text))
		}
		if len(got) == 0 {
			continue
		}
		if first == nil {
			first = &got[0]
		} else if first != &got[0] {
			t.Fatal("buffer did not reuse its vector")
		}
	}
	if v := buf.Embed(nil, phrase); v != nil {
		t.Error("nil model returned a stale vector")
	}
	if !slices.Equal(owned, want) || &owned[0] == first {
		t.Error("changed a caller-owned vector")
	}
}

func TestPrintableASCIINormalization(t *testing.T) {
	var printable strings.Builder
	for i := 32; i <= 126; i++ {
		printable.WriteByte(byte(i))
	}
	for _, s := range []string{printable.String(), "A\tB\nC\rD", "A\x00B\x7fC", "Summarize 行", "Résumé", "a\xffb"} {
		if got, want := normalize(s), normalizeUnicode(s); got != want {
			t.Errorf("%q normalized to %q, want %q", s, got, want)
		}
	}
}

func TestBestHalfWindowMatchesSequentialEmbed(t *testing.T) {
	m := Default()
	query := m.Embed("filter client settings by prefix")
	vocab := []string{
		"open", "database", "connection", "pool", "timeout", "retry", "backoff",
		"validate", "header", "token", "session", "cookie", "refresh", "expire",
		"filter", "client", "settings", "prefix", "expose", "public", "config",
		"serialize", "json", "payload", "stream", "flush", "close", "socket",
	}
	sequential := func(words []string, half int, q []float32) string {
		width := 2 * half
		var buf Buffer
		var best float64
		var text string
		for i := 0; i < len(words); i += half {
			part := strings.Join(words[i:min(len(words), i+width)], " ")
			v := buf.Embed(m, part)
			if s := cosine(q, v); s > best {
				best = s
				text = part
			}
			if i+width >= len(words) {
				break
			}
		}
		return text
	}
	var buf Buffer
	for _, n := range []int{0, 1, 7, 10, 11, 20, 21, 25, 30, 85, 512} {
		words := make([]string, n)
		for i := range words {
			words[i] = vocab[i%len(vocab)]
		}
		got := buf.BestHalfWindow(m, words, 10, query)
		want := sequential(words, 10, query)
		if got != want {
			t.Fatalf("len=%d: got %q, want %q", n, got, want)
		}
	}
	if got := buf.BestHalfWindow(nil, vocab, 10, query); got != "" {
		t.Fatalf("nil model: got %q", got)
	}
	if got := buf.BestHalfWindow(m, []string{"zzzzunknownword12345"}, 10, query); got != sequential([]string{"zzzzunknownword12345"}, 10, query) {
		t.Fatalf("unknown word mismatch: %q", got)
	}
}

func BenchmarkBestHalfWindow(b *testing.B) {
	m := Default()
	query := m.Embed("filter client settings by prefix")
	base := []string{"open", "database", "connection", "timeout", "retry", "filter", "client", "settings", "prefix", "config"}
	words := make([]string, 800)
	for i := range words {
		words[i] = base[i%len(base)]
	}
	var buf Buffer
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = buf.BestHalfWindow(m, words, 10, query)
	}
}
