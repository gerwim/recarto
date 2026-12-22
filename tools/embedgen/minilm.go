package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// sentence-transformers/all-MiniLM-L6-v2 at
// 1110a243fdf4706b3f48f1d95db1a4f5529b4d41. Use the original vocabulary.
const (
	miniModelSHA  = "53aa51172d142c89d9012cce15ae4d6cc0ca6895895114379cacb4fab128d9db"
	miniVocabSHA  = "07eced375cec144d27c900241f3e339478dec958f92fddbc551f295c992038a3"
	miniWidth     = 384
	miniMaxTokens = 128
)

func generateMiniLM(modelPath, vocabPath, outDir string) error {
	model, err := readPinned(modelPath, miniModelSHA)
	if err != nil {
		return err
	}
	vocab, err := readPinned(vocabPath, miniVocabSHA)
	if err != nil {
		return err
	}
	t, err := loadTensors(model)
	if err != nil {
		return err
	}
	asset, err := packMiniLM(t)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "all-MiniLM-L6-v2.i8"), asset, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "vocab.txt"), vocab, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d bytes, int8 sha256 %s\n", len(asset), digest(asset))
	return nil
}

// Pack in inference order. Only linear and token embedding matrices
// are quantized. No padding, unused pooler or training state is stored.
func packMiniLM(t *tensors) ([]byte, error) {
	words, err := t.read("embeddings.word_embeddings.weight", 30522, miniWidth)
	if err != nil {
		return nil, err
	}
	positions, err := t.read("embeddings.position_embeddings.weight", 512, miniWidth)
	if err != nil {
		return nil, err
	}
	segments, err := t.read("embeddings.token_type_embeddings.weight", 2, miniWidth)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 23_000_000)
	out = append(out, "RCMINI1\x00"...)
	out = append(out, quantize(words, miniWidth)...)
	// Recarto encodes a single sentence, always segment 0.
	for i := range miniMaxTokens * miniWidth {
		v := value(positions, i) + value(segments, i%miniWidth)
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(v))
	}
	p := packer{t: t, data: out}
	p.norm("embeddings.LayerNorm")
	for i := range 6 {
		prefix := fmt.Sprintf("encoder.layer.%d.", i)
		for _, name := range []string{"query", "key", "value"} {
			p.linear(prefix+"attention.self."+name, miniWidth, miniWidth)
		}
		p.linear(prefix+"attention.output.dense", miniWidth, miniWidth)
		p.norm(prefix + "attention.output.LayerNorm")
		p.linear(prefix+"intermediate.dense", miniWidth, 4*miniWidth)
		p.linear(prefix+"output.dense", 4*miniWidth, miniWidth)
		p.norm(prefix + "output.LayerNorm")
	}
	if p.err != nil {
		return nil, p.err
	}
	return p.data, nil
}

type packer struct {
	t    *tensors
	data []byte
	err  error
}

func (p *packer) add(name string, shape ...int) {
	if p.err != nil {
		return
	}
	data, err := p.t.read(name, shape...)
	if err != nil {
		p.err = err
		return
	}
	if len(shape) == 2 {
		data = quantize(data, shape[1])
	}
	p.data = append(p.data, data...)
}

func (p *packer) norm(name string) {
	p.add(name+".weight", miniWidth)
	p.add(name+".bias", miniWidth)
}

func (p *packer) linear(name string, in, out int) {
	p.add(name+".weight", out, in)
	p.add(name+".bias", out)
}
