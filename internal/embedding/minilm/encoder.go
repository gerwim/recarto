//go:build cgo

package minilm

import (
	"context"
	"math"
)

func (n *norm) apply(x []float32, residual []float32) {
	for i, v := range residual {
		x[i] += v
	}
	for i := 0; i < len(x); i += Dim {
		row := x[i : i+Dim]
		var sum, square float64
		for _, v := range row {
			sum += float64(v)
			square += float64(v) * float64(v)
		}
		mean := sum / Dim
		inv := float32(1 / math.Sqrt(square/Dim-mean*mean+1e-12))
		for j, v := range row {
			row[j] = (v-float32(mean))*inv*n.scale[j] + n.bias[j]
		}
	}
}

type workspace struct {
	hidden, query, key, value, mixed, temp [limit * Dim]float32
	expanded                               [limit * inner]float32
	quant                                  [limit * inner]int8
	scales                                 [limit]float32
}

// Each token has its own scale. Input activations are shared across
// the query, key and value projections.
func (w *workspace) quantize(src []float32, n int) {
	k := len(src) / n
	for i := 0; i < n; i++ {
		var peak float32
		row := src[i*k : (i+1)*k]
		for _, v := range row {
			peak = max(peak, v, -v)
		}
		scale := max(peak, 1e-12) / 127
		w.scales[i] = scale
		inv := 1 / scale
		for j, v := range row {
			w.quant[i*k+j] = int8(math.RoundToEven(float64(v * inv)))
		}
	}
}

// Piecewise linear interpolation over [-6,6]. Outside this range
// GELU differs from max(0,x) by less than 1e-8.
const geluResolution = 256

var geluTable = func() [12*geluResolution + 1]float32 {
	var t [12*geluResolution + 1]float32
	for i := range t {
		x := float64(i)/geluResolution - 6
		t[i] = float32(0.5 * x * (1 + math.Erf(x/math.Sqrt2)))
	}
	return t
}()

func gelu(v []float32) {
	for i, x := range v {
		p := x*geluResolution + 6*geluResolution
		j := int(p)
		if uint(j) < uint(len(geluTable)-1) {
			v[i] = geluTable[j] + (p-float32(j))*(geluTable[j+1]-geluTable[j])
		} else {
			v[i] = max(x, 0)
		}
	}
}

func (m *Model) encode(ctx context.Context, w *workspace, ids []int32) []float32 {
	n := len(ids)
	hidden := w.hidden[:n*Dim]
	for i, token := range ids {
		id := int(token)
		row := m.word.data[id*Dim : (id+1)*Dim]
		scale := m.word.scales[id]
		for j, b := range row {
			hidden[i*Dim+j] = m.position[i*Dim+j] + scale*float32(int8(b))
		}
	}
	m.embedding.apply(hidden, nil)
	tmp, expanded := w.temp[:n*Dim], w.expanded[:n*inner]
	for i := range m.layers {
		if ctx.Err() != nil {
			return nil
		}
		layer := &m.layers[i]

		// Multi-head self-attention, residual connection and normalization.
		w.quantize(hidden, n)
		layer.query.mul(w, n, w.query[:])
		layer.key.mul(w, n, w.key[:])
		layer.value.mul(w, n, w.value[:])
		w.attention(n)
		w.quantize(w.mixed[:n*Dim], n)
		layer.projection.mul(w, n, tmp)
		layer.attention.apply(tmp, hidden)

		// Feed-forward network and the second residual connection.
		w.quantize(tmp, n)
		layer.up.mul(w, n, expanded)
		gelu(expanded)
		w.quantize(expanded, n)
		layer.down.mul(w, n, hidden)
		layer.output.apply(hidden, tmp)
	}

	// Mean pooling followed by normalization cancels the 1/n factor.
	out := make([]float32, Dim)
	for i, v := range hidden {
		out[i%Dim] += v
	}
	var l2 float64
	for _, v := range out {
		l2 += float64(v) * float64(v)
	}
	if l2 == 0 {
		return nil
	}
	scale := float32(1 / math.Sqrt(l2))
	for j := range out {
		out[j] *= scale
	}
	return out
}
