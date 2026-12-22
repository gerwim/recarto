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
		return C.RC_AVX2
	}
	if cpu.ARM64.HasASIMDDP {
		return C.RC_DOT
	}
	return C.RC_SCALAR
}()

// Each token has its own scale. Input activations are shared across
// the query, key and value projections.
func (w *workspace) quantize(src []float32, n int) {
	if n < 1 || n > limit || (len(src) != n*Dim && len(src) != n*inner) {
		panic("minilm: unexpected activation shape")
	}
	C.rc_quantize(C.int(n), C.int(len(src)/n), (*C.float)(&src[0]), (*C.schar)(&w.quant[0]), (*C.float)(&w.scales[0]))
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
	C.rc_linear(kernel, C.int(n), C.int(rows), C.int(cols),
		(*C.schar)(&w.quant[0]), (*C.uchar)(&l.data[0]),
		(*C.float)(&w.scales[0]), (*C.float)(&l.scales[0]),
		(*C.float)(&l.bias[0]), (*C.float)(&out[0]))
}

func attention(n int, query, key, value, mixed []float32) {
	C.rc_attention(C.int(n), C.int(Dim),
		(*C.float)(&query[0]), (*C.float)(&key[0]),
		(*C.float)(&value[0]), (*C.float)(&mixed[0]))
}
