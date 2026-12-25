package minilm

/*
#cgo CFLAGS: -O3
#cgo !darwin LDFLAGS: -lm
#include "kernel.h"
*/
import "C"

import "golang.org/x/sys/cpu"

var fastKernel = func() C.int {
	if cpu.X86.HasAVX2 {
		if C.RC_HAVE_VNNI != 0 && cpu.X86.HasAVX512F && cpu.X86.HasAVX512VNNI {
			return C.RC_VNNI
		}
		return C.RC_AVX2
	}
	if cpu.ARM64.HasASIMDDP {
		return C.RC_DOT
	}
	return C.RC_SCALAR
}()

// VNNI multiplies unsigned activations by signed weights. Flipping the
// sign bit adds 128 to each activation. Start each channel at -128 times
// its weight sum to cancel that shift. Even 1536 * 255 * 127 fits int32.
//
// Pack 32 output channels at a time, keeping each group of four bytes
// together for the dot product. Reuse a single tile of scratch space so
// the model doesn't need a second copy of the linear weights.
func (l *linear) prepare() {
	if fastKernel != C.RC_VNNI {
		return
	}
	const channels = 32
	rows := len(l.bias)
	cols := len(l.data) / rows
	if rows%channels != 0 || (cols != Dim && cols != inner) {
		panic("minilm: unexpected linear shape")
	}
	l.offset = make([]int32, rows)
	var tile [channels * inner]byte
	for j := 0; j < rows; j += channels {
		for i := range channels {
			row := l.data[(j+i)*cols : (j+i+1)*cols]
			var sum int32
			for k := 0; k < cols; k += 4 {
				at := k*channels + 4*i
				copy(tile[at:at+4], row[k:k+4])
				for _, v := range row[k : k+4] {
					sum += int32(int8(v))
				}
			}
			l.offset[j+i] = -128 * sum
		}
		copy(l.data[j*cols:], tile[:channels*cols])
	}
}

// Each token has its own scale. Input activations are shared across
// the query, key and value projections.
func (w *workspace) quantize(src []float32, n int) {
	if n < 1 || n > limit || (len(src) != n*Dim && len(src) != n*inner) {
		panic("minilm: unexpected activation shape")
	}
	C.rc_quantize(fastKernel, C.int(n), C.int(len(src)/n), (*C.float)(&src[0]), (*C.schar)(&w.quant[0]), (*C.float)(&w.scales[0]))
}

// The kernels only see buffers of fixed model dimensions. No Go pointer
// is retained after the call. The final partial tile reads the padded
// rows of workspace.quant and writes only the requested output rows.
func (l *linear) mul(w *workspace, n int, out []float32) {
	l.multiply(w, n, out, fastKernel)
}

func (l *linear) multiply(w *workspace, n int, out []float32, kernel C.int) {
	rows := len(l.bias)
	cols := len(l.data) / rows
	var offset *C.int32_t
	if kernel == C.RC_VNNI {
		offset = (*C.int32_t)(&l.offset[0])
	}
	C.rc_linear(kernel, C.int(n), C.int(rows), C.int(cols),
		(*C.schar)(&w.quant[0]), (*C.uchar)(&l.data[0]), offset,
		(*C.float)(&w.scales[0]), (*C.float)(&l.scales[0]),
		(*C.float)(&l.bias[0]), (*C.float)(&out[0]))
}

func attention(n int, query, key, value, mixed []float32) {
	C.rc_attention(C.int(n), C.int(Dim),
		(*C.float)(&query[0]), (*C.float)(&key[0]),
		(*C.float)(&value[0]), (*C.float)(&mixed[0]))
}

func (n *norm) apply(x, residual []float32) {
	if len(x) == 0 {
		return
	}
	if len(x)%Dim != 0 || len(n.bias) != Dim || len(n.scale) != Dim ||
		(len(residual) != 0 && len(residual) != len(x)) {
		panic("minilm: unexpected normalization shape")
	}
	var r *C.float
	if len(residual) > 0 {
		r = (*C.float)(&residual[0])
	}
	C.rc_norm(C.int(len(x)/Dim), C.int(Dim), (*C.float)(&x[0]), r,
		(*C.float)(&n.scale[0]), (*C.float)(&n.bias[0]))
}

func gelu(v []float32) {
	if len(v) > 0 {
		C.rc_gelu(fastKernel, C.int(len(v)), (*C.float)(&v[0]), (*C.float)(&geluTable[0]), C.int(geluResolution))
	}
}

func (l *linear) offsetPtr() *C.int32_t {
	if fastKernel == C.RC_VNNI {
		return (*C.int32_t)(&l.offset[0])
	}
	return nil
}

func (b *block) forward(w *workspace, n int) {
	C.rc_layer(fastKernel, C.int(n), C.int(Dim), C.int(inner),
		(*C.float)(&w.hidden[0]), (*C.float)(&w.temp[0]), (*C.float)(&w.expanded[0]),
		(*C.schar)(&w.quant[0]), (*C.float)(&w.scales[0]),
		(*C.uchar)(&b.query.data[0]), b.query.offsetPtr(), (*C.float)(&b.query.scales[0]), (*C.float)(&b.query.bias[0]),
		(*C.uchar)(&b.key.data[0]), b.key.offsetPtr(), (*C.float)(&b.key.scales[0]), (*C.float)(&b.key.bias[0]),
		(*C.uchar)(&b.value.data[0]), b.value.offsetPtr(), (*C.float)(&b.value.scales[0]), (*C.float)(&b.value.bias[0]),
		(*C.uchar)(&b.projection.data[0]), b.projection.offsetPtr(), (*C.float)(&b.projection.scales[0]), (*C.float)(&b.projection.bias[0]),
		(*C.float)(&b.attention.scale[0]), (*C.float)(&b.attention.bias[0]),
		(*C.uchar)(&b.up.data[0]), b.up.offsetPtr(), (*C.float)(&b.up.scales[0]), (*C.float)(&b.up.bias[0]),
		(*C.uchar)(&b.down.data[0]), b.down.offsetPtr(), (*C.float)(&b.down.scales[0]), (*C.float)(&b.down.bias[0]),
		(*C.float)(&b.output.scale[0]), (*C.float)(&b.output.bias[0]),
		(*C.float)(&geluTable[0]), C.int(geluResolution))
}
