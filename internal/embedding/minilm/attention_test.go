//go:build cgo

package minilm

import (
	"math"
	"math/rand/v2"
	"testing"
)

// Compare each head with an independent, double-precision softmax.
// The offset within a row changes by head, while successive keys
// and values in that head are a full model width apart.
func TestAttention(t *testing.T) {
	rng := rand.New(rand.NewPCG(803, 521))
	for _, n := range []int{1, 3, 17, limit} {
		q, k := make([]float32, n*Dim), make([]float32, n*Dim)
		v, dst := make([]float32, n*Dim), make([]float32, n*Dim)
		for i := range q {
			q[i] = float32(rng.NormFloat64())
			k[i] = float32(rng.NormFloat64())
			v[i] = float32(rng.NormFloat64())
		}
		// An unshifted exponential would overflow on this row.
		q[0], k[0] = 50, 50
		attention(n, q, k, v, dst)
		const head = 32
		for start := 0; start < len(q); start += head {
			var scores [limit]float64
			peak := math.Inf(-1)
			for i := range n {
				for j := range head {
					scores[i] += float64(q[start+j]) * float64(k[i*Dim+start%Dim+j])
				}
				scores[i] /= math.Sqrt(head)
				peak = max(peak, scores[i])
			}
			var sum float64
			var want [head]float64
			for i, score := range scores[:n] {
				weight := math.Exp(score - peak)
				sum += weight
				for j := range head {
					want[j] += weight * float64(v[i*Dim+start%Dim+j])
				}
			}
			for j, x := range want {
				got := float64(dst[start+j])
				if math.IsNaN(got) || math.Abs(got-x/sum) > 1e-5 {
					t.Fatalf("%d tokens at %d: got %g, want %g", n, start+j, got, x/sum)
				}
			}
		}
	}
}
