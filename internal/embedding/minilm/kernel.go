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

// The kernels only see buffers of fixed model dimensions. No Go pointer
// is retained after either call. The final partial tile reads the padded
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

func (w *workspace) attention(n int) {
	C.rc_attention(C.int(n), C.int(Dim),
		(*C.float)(&w.query[0]), (*C.float)(&w.key[0]),
		(*C.float)(&w.value[0]), (*C.float)(&w.mixed[0]))
}
