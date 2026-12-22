//go:build cgo

package minilm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAssetIntegrity(t *testing.T) {
	if got := fmt.Sprintf("%x", sha256.Sum256(weights)); got != "c45ef5ba13b70bbe80041ae282e8b39a3b8635685468d1017aca6c7e17bdf978" {
		t.Errorf("unexpected model digest %s", got)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(vocab)); got != "07eced375cec144d27c900241f3e339478dec958f92fddbc551f295c992038a3" {
		t.Errorf("unexpected vocabulary digest %s", got)
	}
	if load(weights[:len(weights)-1], vocab) != nil || load(weights, nil) != nil {
		t.Error("accepted a truncated asset")
	}
}

func TestParityWithReference(t *testing.T) {
	var cases []struct {
		Text string
		IDs  []int32
		Vec  []float32
	}
	data, err := os.ReadFile("testdata/parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &cases); err != nil || len(cases) != 8 {
		t.Fatalf("invalid reference fixture: %v", err)
	}
	m := Default()
	if m == nil {
		t.Fatal("model initialization failed")
	}
	for i, tc := range cases {
		if ids := m.tokenIDs(tc.Text); !slices.Equal(ids, tc.IDs) {
			t.Errorf("case %d tokens %v, want %v", i, ids, tc.IDs)
		}
		got := m.Embed(t.Context(), tc.Text)
		if len(got) != Dim || len(tc.Vec) != Dim {
			t.Fatalf("case %d: dimensions %d, %d", i, len(got), len(tc.Vec))
		}
		var dot, l2 float64
		for j, b := range got {
			dot += float64(b) * float64(tc.Vec[j])
			l2 += float64(b) * float64(b)
		}
		t.Logf("case %d dot %.6f", i, dot)
		if math.IsNaN(dot) || dot < 0.985 || math.Abs(l2-1) > 1e-5 {
			t.Errorf("case %d: reference dot %.6f and squared norm %.6f", i, dot, l2)
		}
	}
}

func TestConcurrentInference(t *testing.T) {
	ctx := t.Context()
	m := Default()
	question := "Which process refreshes the database connections?"
	want := m.Embed(ctx, question)
	want = slices.Clone(want)
	if len(want) != Dim {
		t.Fatal("no reference result")
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			m.Embed(ctx, strings.Repeat("another input ", i+1))
			if got := m.Embed(ctx, question); !slices.Equal(got, want) {
				t.Error("non-deterministic result")
			}
		})
	}
	wg.Wait()
}

func TestCancelWhileBusy(t *testing.T) {
	// With every slot reserved the only way forward is cancellation.
	for range cap(slots) {
		slots <- struct{}{}
	}
	defer func() {
		for range cap(slots) {
			<-slots
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if Default().Embed(ctx, "an interrupted question") != nil || ctx.Err() == nil {
		t.Error("did not stop a queued request on cancellation")
	}
}

func TestSkipInference(t *testing.T) {
	m := Default()
	if m.Embed(t.Context(), " \t\n") != nil {
		t.Error("encoded blank document")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if m.Embed(ctx, "ignored") != nil {
		t.Error("encoded cancelled request")
	}
	if m.encode(ctx, &workspace{}, []int32{cls, sep}) != nil {
		t.Error("interrupted inference returned a vector")
	}
}

// Exercise signed extremes, zeros and the final short tile. On a
// machine without SIMD support this still tests the portable C path
// against the Go dot product.
func TestQuantizedMultiply(t *testing.T) {
	t.Logf("kernel %d", fastKernel)
	rng := rand.New(rand.NewPCG(4, 11))
	const outputs = 8
	w := &workspace{}
	for _, k := range []int{Dim, inner} {
		l := linear{matrix{make([]float32, outputs), make([]byte, outputs*k)}, make([]float32, outputs)}
		for j := range outputs {
			l.scales[j] = 1
			for i := range k {
				v := int8(rng.IntN(255) - 127)
				if j == 0 {
					v = -127
				}
				l.data[j*k+i] = byte(v)
			}
		}
		for i := range 8 {
			w.scales[i] = 1
			for j := range k {
				w.quant[i*k+j] = int8(rng.IntN(255) - 127)
				if i < 3 {
					w.quant[i*k+j] = int8(127 * (i - 1))
				}
			}
		}
		for n := 1; n <= 8; n++ {
			out := make([]float32, (n+4)*outputs)
			ref := make([]float32, len(out))
			l.mul(w, n, out)
			l.multiply(w, n, ref, 0)
			if !slices.Equal(out, ref) {
				t.Fatalf("kernel differs from portable implementation, n=%d k=%d", n, k)
			}
			for idx, v := range out {
				var sum int32
				if idx < n*outputs {
					for j := range k {
						sum += int32(w.quant[idx/outputs*k+j]) * int32(int8(l.data[idx%outputs*k+j]))
					}
				}
				if v != float32(sum) {
					t.Fatalf("n=%d k=%d output[%d] = %v, want %v", n, k, idx, v, float32(sum))
				}
			}
		}
	}
}

func TestGELU(t *testing.T) {
	for i := -10000; i <= 10000; i++ {
		x := float32(i) / 1000
		value := []float32{x}
		gelu(value)
		want := 0.5 * float64(x) * (1 + math.Erf(float64(x)/math.Sqrt2))
		if math.Abs(float64(value[0])-want) > 0.000003 {
			t.Fatalf("GELU(%v) = %.8f, want %.8f", x, value[0], want)
		}
	}
}

func BenchmarkEmbed(b *testing.B) {
	m := Default()
	for _, n := range []int{16, 32, 128} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			text := strings.Repeat("hello ", n-2)
			b.ReportAllocs()
			for b.Loop() {
				m.Embed(b.Context(), text)
			}
		})
	}
}
