// Package embedding embeds the pinned, quantized potion-base-8M model.
package embedding

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"
)

const (
	// Revision is the pinned revision of minishlab/potion-base-8M on Hugging Face.
	Revision = "bf8b056"
	// ModelID identifies model + revision + quantization + tokenizer recipe. Bump
	// the suffix whenever tokenization, pooling or quantization changes.
	ModelID   = "potion-base-8M@" + Revision + "/int8/v1"
	modelRows = 29528
	maxPieces = 2048
	modelDim  = 256
)

// License is the potion-base-8M licence and its vocabulary notice.
//
//go:embed assets/LICENSE
var License string

//go:embed assets/potion-base-8M.i8
var matrixAsset []byte

//go:embed assets/potion-base-8M.vocab
var vocabAsset []byte

// Model is a static Model2Vec embedder. The embedded matrix is read in place;
// parsed maps and scales are initialized once and then immutable.
type Model struct {
	once      sync.Once
	failed    bool
	tokenizer *WordPiece
	scales    []float32
	data      []byte
}

var defaultModel = &Model{}

// Default returns the process-wide model over the binary's embedded assets.
func Default() *Model { return defaultModel }

func (m *Model) ID() string { return ModelID }
func (m *Model) Dim() int   { return modelDim }

func (m *Model) load() {
	m.once.Do(func() {
		if len(matrixAsset) < 16 || string(matrixAsset[:8]) != "RCEMB1\x00\x00" ||
			binary.LittleEndian.Uint32(matrixAsset[8:12]) != modelRows ||
			binary.LittleEndian.Uint32(matrixAsset[12:16]) != modelDim {
			m.failed = true
			return
		}
		want := 16 + modelRows*4 + modelRows*modelDim
		if len(matrixAsset) != want {
			m.failed = true
			return
		}
		m.scales = make([]float32, modelRows)
		for i := range m.scales {
			m.scales[i] = math.Float32frombits(binary.LittleEndian.Uint32(matrixAsset[16+i*4:]))
		}
		m.data = matrixAsset[16+modelRows*4:]
		var err error
		m.tokenizer, err = NewWordPiece(vocabAsset, modelRows)
		m.failed = err != nil
	})
}

// Embed returns an L2-normalized embedding, or nil when no tokens are known or
// an embedded asset is invalid. At most 2048 WordPiece tokens are pooled.
func (m *Model) Embed(text string) []float32 {
	var buf Buffer
	return buf.Embed(m, text)
}

// Buffer reuses the storage for successive, short-lived embeddings.
// Its zero value is ready to use. It belongs to one caller at a time.
type Buffer struct {
	ids    []int32
	vector []float32
}

// Embed returns a vector valid until the next call on this buffer.
// Use Model.Embed when the result needs to outlive the next call.
func (b *Buffer) Embed(m *Model, text string) []float32 {
	inv := b.pool(m, text)
	if inv == 0 {
		return nil
	}
	for i := range b.vector {
		b.vector[i] *= inv
	}
	return b.vector
}

// pool retains the tokens and the unnormalized sum until the next call.
func (b *Buffer) pool(m *Model, text string) float32 {
	if m == nil {
		return 0
	}
	m.load()
	if m.failed {
		return 0
	}
	b.ids = m.tokenizer.encode(b.ids[:0], text, maxPieces, -1)
	if len(b.ids) == 0 {
		return 0
	}
	if b.vector == nil {
		b.vector = make([]float32, modelDim)
	} else {
		clear(b.vector)
	}
	vec := b.vector
	for _, id := range b.ids {
		row := int(id) * modelDim
		scale := m.scales[id]
		for col := range vec {
			vec[col] += scale * float32(int8(m.data[row+col]))
		}
	}
	var norm2 float64
	for _, x := range vec {
		norm2 += float64(x) * float64(x)
	}
	if norm2 == 0 {
		return 0
	}
	return float32(1 / math.Sqrt(norm2))
}
