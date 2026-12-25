package main

import (
	"encoding/binary"
	"math"
	"slices"
	"testing"
)

func TestLoadTensors(t *testing.T) {
	header := []byte(`{"item":{"dtype":"F32","shape":[2],"data_offsets":[4,12]}}`)
	source := binary.LittleEndian.AppendUint64(nil, uint64(len(header)))
	source = append(source, header...)
	source = append(source, make([]byte, 12)...)
	for _, n := range []int{0, 7, 9, 8 + len(header) - 1} {
		if _, err := loadTensors(source[:n]); err == nil {
			t.Errorf("accepted a %d-byte header", n)
		}
	}
	f, err := loadTensors(source)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := f.read("item", 2); err != nil || len(data) != 8 {
		t.Fatalf("read returned %d bytes, %v", len(data), err)
	}
	for _, k := range []string{"unknown", "item"} {
		if _, err := f.read(k, 1, 2); err == nil {
			t.Errorf("wrong shape accepted for %q", k)
		}
	}
	f.data = f.data[:11]
	if _, err := f.read("item", 2); err == nil {
		t.Error("accepted a truncated payload")
	}
}

func TestQuantizePerRow(t *testing.T) {
	var raw []byte
	for _, x := range []float32{0, 0, 0, 127, -127, 0.5, -254, 127, 2} {
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(x))
	}
	got := quantize(raw, 3)
	for i, scale := range []float32{0, 1, 2} {
		if value(got, i) != scale {
			t.Errorf("row %d scale is %f, want %f", i, value(got, i), scale)
		}
	}
	if want := []byte{0, 0, 0, 127, 129, 1, 129, 64, 1}; !slices.Equal(got[12:], want) {
		t.Errorf("weights are %v, want %v", got[12:], want)
	}
}
