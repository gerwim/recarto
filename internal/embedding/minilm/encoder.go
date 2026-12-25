//go:build cgo

package minilm

import (
	"context"
	"math"
)

type workspace struct {
	hidden, temp [limit * Dim]float32
	expanded     [limit * inner]float32
	quant        [limit * inner]int8
	scales       [limit]float32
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
	for i := range m.layers {
		if ctx.Err() != nil {
			return nil
		}
		m.layers[i].forward(w, n)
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
