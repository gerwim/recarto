//go:build cgo && retrieval_eval

package minilm

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// Compare the digest across builds on the same host. Different hardware
// and compilers can round floating point expressions differently.
func TestEmbeddingDigest(t *testing.T) {
	m := Default()
	rng := rand.New(rand.NewPCG(1234, 259))
	words := strings.Fields("GetNextWaitInterval tracks the elapsed milliseconds until the next due billing date for an invoice API when adding new string Which character count causes the file to reset using the class required")
	h := sha256.New()
	for n := 1; n <= limit; n += 3 {
		var text strings.Builder
		for range n {
			text.WriteString(words[rng.IntN(len(words))])
			text.WriteByte(' ')
		}
		vec := m.Embed(t.Context(), text.String())
		if len(vec) != Dim {
			t.Fatalf("got %d elements at %d words", len(vec), n)
		}
		for _, x := range vec {
			h.Write(binary.LittleEndian.AppendUint32(nil, math.Float32bits(x)))
		}
	}
	t.Logf("kernel %d, embeddings %x", fastKernel, h.Sum(nil))
}
