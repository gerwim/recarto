package embedding

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

func TestProjectionMatchesDirectCosine(t *testing.T) {
	m := Default()
	docs := []string{
		"create temporary files in the requested directory",
		"compress buf. compress a buffer of bytes",
		"  Déjà-vu / Ångström 投影 요청 / λειτουργία",
		"TCPListener.spawn_listener",
		"file file file open file",
		strings.Repeat("client request ", maxPieces) + "beyond the token limit",
	}
	var enc Buffer
	var packed [][]byte
	for _, doc := range docs {
		prefix := []byte("metadata")
		data := enc.AppendDocument(bytes.Clone(prefix), m, doc)
		if !bytes.HasPrefix(data, prefix) || len(data) == len(prefix) {
			t.Fatalf("invalid record length %d", len(data))
		}
		packed = append(packed, data[len(prefix):])
	}
	for _, query := range []string{"how are new files created", "zip the data", docs[0]} {
		q := m.Embed(query)
		p := m.Project(q)
		if p == nil {
			t.Fatal("missing query projection")
		}
		for i, doc := range docs {
			var dot float32
			for j, w := range m.Embed(doc) {
				dot += w * q[j]
			}
			got := p.Similarity(packed[i])
			if want := max(0, dot); math.Abs(float64(got-want)) > 1e-5 {
				t.Errorf("query %q, doc %d: compact %.8g, direct %.8g", query, i, got, want)
			}
		}
	}
}

func TestProjectionMissingAndInvalidDocuments(t *testing.T) {
	m := Default()
	var b Buffer
	for _, tc := range []struct {
		m    *Model
		text string
	}{{nil, "hello"}, {m, ""}, {m, strings.Repeat("q", 200)}} {
		if dst := b.AppendDocument([]byte("prefix"), tc.m, tc.text); string(dst) != "prefix" {
			t.Fatalf("unavailable embedding appended %d bytes", len(dst)-6)
		}
	}
	q := m.Embed("hello")
	valid := b.AppendDocument(nil, m, "hello")
	for _, p := range []*Projection{nil, m.Project(nil), m.Project(q[:5]), (*Model)(nil).Project(q)} {
		if p.Similarity(valid) != 0 {
			t.Fatal("query without a vector produced a match")
		}
	}
	p := m.Project(q)
	invalidToken := bytes.Clone(valid)
	binary.LittleEndian.PutUint16(invalidToken[4:], modelRows)
	for _, doc := range [][]byte{nil, valid[:3], valid[:4], valid[:5], invalidToken, make([]byte, 6+2*maxPieces)} {
		if p.Similarity(doc) != 0 {
			t.Errorf("scored a malformed document of length %d", len(doc))
		}
	}
	for _, n := range []float32{0, -1, float32(math.NaN()), float32(math.Inf(1)), math.MaxFloat32} {
		binary.LittleEndian.PutUint32(valid, math.Float32bits(n))
		if p.Similarity(valid) != 0 {
			t.Errorf("scored invalid normalization factor %v", n)
		}
	}
}
