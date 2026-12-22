package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
)

type tensorInfo struct {
	DType       string `json:"dtype"`
	Shape       []int  `json:"shape"`
	DataOffsets []int  `json:"data_offsets"`
}

type tensors struct {
	header map[string]tensorInfo
	data   []byte
}

func readPinned(path, want string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if got := digest(data); got != want {
		return nil, fmt.Errorf("%s sha256 = %s, want %s", path, got, want)
	}
	return data, nil
}

func loadTensors(model []byte) (*tensors, error) {
	if len(model) < 8 {
		return nil, fmt.Errorf("safetensors file is shorter than its header length")
	}
	headerLen := binary.LittleEndian.Uint64(model[:8])
	if headerLen > uint64(len(model)-8) {
		return nil, fmt.Errorf("safetensors header length %d exceeds file", headerLen)
	}
	t := &tensors{data: model[8+headerLen:]}
	if err := json.Unmarshal(model[8:8+headerLen], &t.header); err != nil {
		return nil, fmt.Errorf("decode safetensors header: %w", err)
	}
	return t, nil
}

// Require the expected name, type, shape and byte count before slicing.
// Only the two pinned models are supported.
func (t *tensors) read(name string, shape ...int) ([]byte, error) {
	info, ok := t.header[name]
	if !ok || info.DType != "F32" || !slices.Equal(info.Shape, shape) || len(info.DataOffsets) != 2 {
		return nil, fmt.Errorf("unexpected %s tensor metadata: %+v", name, info)
	}
	size := 4
	for _, dim := range shape {
		size *= dim
	}
	start, end := info.DataOffsets[0], info.DataOffsets[1]
	if start < 0 || end < start || end > len(t.data) || end-start != size {
		return nil, fmt.Errorf("invalid %s data offsets %v", name, info.DataOffsets)
	}
	return t.data[start:end:end], nil
}

func value(data []byte, i int) float32 {
	return math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
}

// Quantize a row-major F32 matrix symmetrically. Store a little-endian
// scale per row followed by int8 weights in [-127,127]. A zero row has
// zero scale and zero weights.
func quantize(data []byte, cols int) []byte {
	rows := len(data) / (4 * cols)
	out := make([]byte, rows*(4+cols))
	weights := out[rows*4:]
	for row := range rows {
		src := data[row*cols*4 : (row+1)*cols*4]
		var peak float32
		for col := range cols {
			x := value(src, col)
			peak = max(peak, x, -x)
		}
		scale := peak / 127
		if scale == 0 {
			continue
		}
		binary.LittleEndian.PutUint32(out[row*4:], math.Float32bits(scale))
		for col := range cols {
			x := value(src, col)
			q := math.Round(float64(x) / float64(scale))
			weights[row*cols+col] = byte(int8(max(-127, min(127, q))))
		}
	}
	return out
}
