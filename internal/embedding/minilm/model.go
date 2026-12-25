//go:build cgo

package minilm

import (
	"context"
	_ "embed"
	"encoding/binary"
	"math"
	"runtime"
	"sync"

	"github.com/gerwim/recarto/internal/embedding"
)

const (
	inner   = 4 * Dim
	limit   = 128
	rows    = 30522
	unknown = 100
	cls     = 101
	sep     = 102
)

// Only shared may load these bytes. On VNNI CPUs the loader rearranges
// the linear weights in place before publishing the immutable model.
//
//go:embed assets/all-MiniLM-L6-v2.i8
var weights []byte

//go:embed assets/vocab.txt
var vocab []byte

// Model is immutable and shared across repositories. The int8 matrices
// point directly into the embedded data.
type Model struct {
	tokenizer *embedding.WordPiece
	word      matrix
	position  []float32
	embedding norm
	layers    [6]block
}

type block struct {
	query, key, value, projection linear
	attention                     norm
	up, down                      linear
	output                        norm
}

type norm struct{ scale, bias []float32 }
type matrix struct {
	scales []float32
	data   []byte
}
type linear struct {
	matrix
	bias   []float32
	offset []int32
}

var shared = sync.OnceValue(func() *Model { return load(weights, vocab) })

// Default lazily initializes the model. A malformed asset disables the
// second retrieval pass without affecting the first.
func Default() *Model { return shared() }

func load(data, vocabulary []byte) *Model {
	// Fixed layout from tools/embedgen. All offsets are constants of
	// this architecture and never read from the file or the database.
	const magic = "RCMINI1\x00"
	const assetSize = 22_861_808
	if len(data) != assetSize || string(data[:len(magic)]) != magic {
		return nil
	}
	tokenizer, err := embedding.NewWordPiece(vocabulary, rows)
	if err != nil {
		return nil
	}
	r := reader(data[len(magic):])
	m := &Model{
		tokenizer: tokenizer,
		word:      r.matrix(rows, Dim),
		position:  r.floats(limit * Dim),
		embedding: r.norm(),
	}
	for i := range m.layers {
		m.layers[i] = block{
			query:      r.linear(Dim, Dim),
			key:        r.linear(Dim, Dim),
			value:      r.linear(Dim, Dim),
			projection: r.linear(Dim, Dim),
			attention:  r.norm(),
			up:         r.linear(Dim, inner),
			down:       r.linear(inner, Dim),
			output:     r.norm(),
		}
	}
	if len(r) != 0 {
		return nil
	}
	return m
}

type reader []byte

func (r *reader) take(n int) []byte {
	data := (*r)[:n:n]
	*r = (*r)[n:]
	return data
}

func (r *reader) floats(n int) []float32 {
	data := r.take(4 * n)
	v := make([]float32, n)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return v
}

func (r *reader) norm() norm                   { return norm{r.floats(Dim), r.floats(Dim)} }
func (r *reader) matrix(rows, cols int) matrix { return matrix{r.floats(rows), r.take(rows * cols)} }
func (r *reader) linear(in, out int) linear {
	l := linear{matrix: r.matrix(out, in), bias: r.floats(out)}
	l.prepare()
	return l
}

func (m *Model) tokenIDs(text string) []int32 {
	pieces := m.tokenizer.Encode(text, limit-2, unknown)
	if len(pieces) == 0 {
		return nil
	}
	ids := make([]int32, len(pieces)+2)
	ids[0], ids[len(ids)-1] = cls, sep
	copy(ids[1:], pieces)
	return ids
}

// Share the CPU and scratch-space limits across concurrent MCP calls.
// Allocate a workspace (about 1.3 MiB) only when concurrency requires
// another one. Repeated collections must not force a new allocation.
// Every checkout reserves a slot first, so returning a workspace before
// releasing its slot always has room in the idle queue.
var (
	slots = make(chan struct{}, min(runtime.GOMAXPROCS(0), maxWorkers))
	idle  = make(chan *workspace, cap(slots))
)

// Embed returns a caller-owned unit vector, or nil for empty input,
// cancellation or an unavailable model.
func (m *Model) Embed(ctx context.Context, text string) []float32 {
	if m == nil || ctx.Err() != nil {
		return nil
	}
	ids := m.tokenIDs(text)
	if len(ids) == 0 {
		return nil
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	var w *workspace
	select {
	case w = <-idle:
	default:
		w = new(workspace)
	}
	defer func() {
		idle <- w
		<-slots
	}()
	return m.encode(ctx, w, ids)
}
