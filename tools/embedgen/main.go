// Command embedgen converts pinned local model files to Recarto's int8 assets.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	modelSHA   = "f65d0f325faadc1e121c319e2faa41170d3fa07d8c89abd48ca5358d9a223de2"
	tokenSHA   = "e67e803f624fb4d67dea1c730d06e1067e1b14d830e2c2202569e3ef0f70bb50"
	rows       = 29528
	dim        = 256
	assetMagic = "RCEMB1\x00\x00"
)

func main() {
	name := flag.String("model", "potion-base-8M", "potion-base-8M or all-MiniLM-L6-v2")
	safetensors := flag.String("safetensors", "", "pinned model.safetensors path")
	tokenizer := flag.String("tokenizer", "", "pinned tokenizer.json or MiniLM vocab.txt path")
	out := flag.String("out", "", "output directory (defaults to the model assets directory)")
	flag.Parse()
	if *safetensors == "" || *tokenizer == "" {
		fatalf("-safetensors and -tokenizer are required")
	}
	build := generate
	dir := "internal/embedding/assets"
	switch *name {
	case "potion-base-8M":
	case "all-MiniLM-L6-v2":
		build = generateMiniLM
		dir = "internal/embedding/minilm/assets"
	default:
		fatalf("unsupported embedding model %q", *name)
	}
	if *out != "" {
		dir = *out
	}
	if err := build(*safetensors, *tokenizer, dir); err != nil {
		fatalf("%v", err)
	}
}

func generate(modelPath, tokenizerPath, outDir string) error {
	model, err := readPinned(modelPath, modelSHA)
	if err != nil {
		return err
	}
	tokenizer, err := readPinned(tokenizerPath, tokenSHA)
	if err != nil {
		return err
	}
	t, err := loadTensors(model)
	if err != nil {
		return err
	}
	data, err := t.read("embeddings", rows, dim)
	if err != nil {
		return err
	}

	var tok struct {
		Model struct {
			Vocab map[string]int `json:"vocab"`
		} `json:"model"`
	}
	if err := json.Unmarshal(tokenizer, &tok); err != nil {
		return fmt.Errorf("decode tokenizer: %w", err)
	}
	if len(tok.Model.Vocab) != rows {
		return fmt.Errorf("vocabulary has %d tokens, want %d", len(tok.Model.Vocab), rows)
	}
	vocab := make([]string, rows)
	for token, id := range tok.Model.Vocab {
		if id < 0 || id >= rows || vocab[id] != "" {
			return fmt.Errorf("vocabulary id %d is out of range or duplicated", id)
		}
		vocab[id] = token
	}
	for id, token := range vocab {
		if token == "" {
			return fmt.Errorf("vocabulary is missing id %d", id)
		}
	}

	asset := make([]byte, 16, 16+rows*4+rows*dim)
	copy(asset[:8], assetMagic)
	binary.LittleEndian.PutUint32(asset[8:12], rows)
	binary.LittleEndian.PutUint32(asset[12:16], dim)
	asset = append(asset, quantize(data, dim)...)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "potion-base-8M.i8"), asset, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "potion-base-8M.vocab"), []byte(strings.Join(vocab, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d rows × %d dimensions; int8 sha256 %s\n", rows, dim, digest(asset))
	return nil
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
