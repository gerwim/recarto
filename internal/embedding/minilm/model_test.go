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

// Capture the original asset before any test loads and packs it.
var assetDigest = sha256.Sum256(weights)

func TestAssetIntegrity(t *testing.T) {
	if got := fmt.Sprintf("%x", assetDigest); got != "c45ef5ba13b70bbe80041ae282e8b39a3b8635685468d1017aca6c7e17bdf978" {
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
	const outputs = 64
	w := &workspace{}
	for _, k := range []int{Dim, inner} {
		l := linear{matrix: matrix{make([]float32, outputs), make([]byte, outputs*k)}, bias: make([]float32, outputs)}
		for j := range outputs {
			l.scales[j] = 1
			for i := range k {
				v := int8(rng.IntN(255) - 127)
				switch j {
				case 0:
					v = -127
				case 1:
					v = 127
				case 2:
					// Cancellation crosses the 128-bit lanes in the wide kernel.
					v = int8(127 * (2*(i/16%2) - 1))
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
				} else if i == 3 {
					w.quant[i*k+j] = int8(127 * (2*(j/16%2) - 1))
				}
			}
		}
		fast := l
		fast.data = slices.Clone(l.data)
		fast.prepare()
		for n := 1; n <= 8; n++ {
			out := make([]float32, (n+4)*outputs)
			ref := make([]float32, len(out))
			fast.mul(w, n, out)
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

// The wide kernel scales its output in vector registers. Exercise
// nonunit scales, bias, many token rows sharing one correction and
// a partial final tile with sentinel values just past the output.
func TestScaledMultiply(t *testing.T) {
	rng := rand.New(rand.NewPCG(12, 31))
	w := &workspace{}
	const outputs = 64
	for _, cols := range []int{Dim, inner} {
		l := linear{matrix: matrix{make([]float32, outputs), make([]byte, outputs*cols)}, bias: make([]float32, outputs)}
		for i := range l.data {
			l.data[i] = byte(rng.IntN(255) - 127)
		}
		for j := range outputs {
			l.scales[j] = rng.Float32() * .01
			l.bias[j] = rng.Float32() - .5
		}
		for j := range w.quant[:limit*cols] {
			w.quant[j] = int8(rng.IntN(255) - 127)
		}
		for i := range w.scales {
			w.scales[i] = rng.Float32() * .03
		}
		fast := l
		fast.data = slices.Clone(l.data)
		fast.prepare()
		for _, n := range []int{1, 6, 17, limit - 1, limit} {
			got := make([]float32, (n+4)*outputs)
			for i := range got {
				got[i] = -12345
			}
			want := slices.Clone(got)
			fast.mul(w, n, got)
			l.multiply(w, n, want, 0)
			for i, v := range got {
				if i >= n*outputs && v != -12345 {
					t.Fatalf("wrote past the last token at %d", i)
				}
				if v != want[i] {
					t.Fatalf("n=%d cols=%d output[%d] = %v, want %v", n, cols, i, v, want[i])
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

func TestGELUInterpolation(t *testing.T) {
	// Cover exact table points, intermediate values and both endpoints.
	// Put out-of-range values in the same vector as interior values.
	values := make([]float32, inner*8)
	for i := range values {
		values[i] = float32(i-6*geluResolution*4) / (geluResolution * 4)
	}
	copy(values, []float32{23, -8, 0, -6.001, -6, 6, 6.001, 4, -4})
	for _, length := range []int{1, 15, 16, 17, inner, len(values)} {
		got := slices.Clone(values[:length])
		gelu(got)
		for i, x := range values[:length] {
			p := x*geluResolution + 6*geluResolution
			j := int(p)
			want := max(x, 0)
			if uint(j) < uint(len(geluTable)-1) {
				want = geluTable[j] + (p-float32(j))*(geluTable[j+1]-geluTable[j])
			}
			if got[i] != want {
				t.Fatalf("interpolation at %v: got %v, want %v", x, got[i], want)
			}
		}
	}
}

func TestResidualNorm(t *testing.T) {
	rng := rand.New(rand.NewPCG(1234, 33))
	floats := func(size int) []float32 {
		v := make([]float32, size)
		for i := range v {
			v[i] = rng.Float32()*4 - 2
		}
		return v
	}
	n := norm{scale: floats(Dim), bias: floats(Dim)}
	src := floats(7 * Dim)
	clear(src[:Dim])
	for _, residual := range [][]float32{nil, floats(len(src))} {
		got := slices.Clone(src)
		n.apply(got, residual)
		want := slices.Clone(src)
		for i, v := range residual {
			want[i] += v
		}
		for i := 0; i < len(want); i += Dim {
			row := want[i : i+Dim]
			var sum, square float64
			for _, v := range row {
				sum += float64(v)
				square += float64(v) * float64(v)
			}
			mean := sum / Dim
			inv := float32(1 / math.Sqrt(square/Dim-mean*mean+1e-12))
			for j, v := range row {
				want := (v-float32(mean))*inv*n.scale[j] + n.bias[j]
				if got[i+j] != want {
					t.Fatalf("normalization at %d: got %v, want %v", i+j, got[i+j], want)
				}
			}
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

func TestEmbedBatch(t *testing.T) {
	model := Default()
	texts := []string{"read bytes", "", "clock", "cfg", "two words", "a single request", "clock"}
	for _, batch := range [][]string{nil, texts[:1], texts} {
		got := model.EmbedBatch(t.Context(), batch)
		if len(got) != len(batch) {
			t.Fatalf("got %d vectors for %d documents", len(got), len(batch))
		}
		for i, text := range batch {
			if !slices.Equal(got[i], model.Embed(t.Context(), text)) {
				t.Errorf("vector %d differs from individual inference", i)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for i, v := range model.EmbedBatch(ctx, texts) {
		if v != nil {
			t.Errorf("unexpected vector %d after cancellation", i)
		}
	}
}

func TestWorkspaceReuseAcrossLengths(t *testing.T) {
	m := Default()
	ctx := t.Context()
	const short = "refresh the cache"
	want := m.Embed(ctx, short)
	// Exercise all slots at the maximum sequence length, then use an
	// incomplete tile. Neither vector can alias the borrowed workspace.
	full := strings.Repeat("data ", limit)
	for _, text := range []string{full, short} {
		fresh := m.encode(ctx, new(workspace), m.tokenIDs(text))
		for range cap(slots) {
			if got := m.Embed(ctx, text); !slices.Equal(got, fresh) {
				t.Fatal("prior sequence changed the result")
			}
		}
	}
	if len(want) != Dim || !slices.Equal(m.Embed(ctx, short), want) {
		t.Fatal("previously returned vector changed")
	}
}

func TestQuantizeActivations(t *testing.T) {
	// Both matrices use signed int8 and a separate scale per token.
	// Include a zero row, signed endpoints and halves rounded to even.
	rng := rand.New(rand.NewPCG(319, 79))
	w := new(workspace)
	for _, width := range []int{Dim, inner} {
		for _, n := range []int{1, 2, 7, limit} {
			src := make([]float32, n*width)
			for i := range src {
				switch i / width {
				case 0:
				case 1:
					src[i] = []float32{-127, -2.5, -1.5, -.5, .5, 1.5, 2.5, 127}[i%8]
				case 2:
					src[i] = rng.Float32() * 1e-14
				default:
					src[i] = rng.Float32()*16 - 8
				}
			}
			w.quantize(src, n)
			for i := range n {
				row := src[i*width : (i+1)*width]
				peak := float32(1e-12)
				for _, v := range row {
					peak = max(peak, v, -v)
				}
				scale := peak / 127
				if scale != w.scales[i] {
					t.Fatalf("scale token %d: %v, want %v", i, w.scales[i], scale)
				}
				for j, v := range row {
					want := int8(math.RoundToEven(float64(v * (1 / scale))))
					if got := w.quant[i*width+j]; got != want {
						t.Fatalf("token %d channel %d: %d, want %d", i, j, got, want)
					}
				}
			}
		}
	}
}
func BenchmarkQuantize(b *testing.B) {
	w := new(workspace)
	rng := rand.New(rand.NewPCG(319, 79))
	for _, width := range []int{Dim, inner} {
		b.Run(fmt.Sprint(width), func(b *testing.B) {
			const tokens = 32
			row := make([]float32, tokens*width)
			for i := range row {
				row[i] = rng.Float32()*12 - 6
			}
			b.SetBytes(int64(tokens * width * 4))
			for b.Loop() {
				w.quantize(row, tokens)
			}
		})
	}
}
