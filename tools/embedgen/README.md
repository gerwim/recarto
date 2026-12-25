# Rebuilding the local embedding models

The converter reads local files and verifies their SHA-256 digests before
decoding either model. Normal builds and Recarto itself do not fetch models.

Download `model.safetensors` and `tokenizer.json` from the pinned
[potion-base-8M release](https://huggingface.co/minishlab/potion-base-8M/tree/bf8b056651a2c21b8d2565580b8569da283cab23)
into a temporary directory. From the repository root, run

```sh
go run ./tools/embedgen -safetensors "$POTION/model.safetensors" \
    -tokenizer "$POTION/tokenizer.json"
```

For the contextual model, use `model.safetensors` and `vocab.txt` from the
pinned [all-MiniLM-L6-v2 release](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2/tree/1110a243fdf4706b3f48f1d95db1a4f5529b4d41).

```sh
go run ./tools/embedgen -model all-MiniLM-L6-v2 \
    -safetensors "$MINILM/model.safetensors" -tokenizer "$MINILM/vocab.txt"
```

Use `-out` to write to a scratch directory for comparison. Each row of
the token and linear weight matrices has its own float32 scale. The
converter rounds to the nearest signed 8-bit value, with ties away from
zero. Biases, layer normalization and position offsets stay in float32.

## Independent reference vectors

The normal Go tests use a checked-in fixture. To regenerate it, add
`tokenizer.json` and `onnx/model.onnx` from the same MiniLM revision
to `$MINILM`. In a separate Python environment with NumPy 1.26.4,
ONNX Runtime 1.19.2 and Tokenizers 0.20.3, run

```sh
python3 tools/embedgen/minilm_reference.py "$MINILM" \
    > internal/embedding/minilm/testdata/parity.json
go test ./internal/embedding/...
```

The script checks the inputs, runs the upstream float32 network with one
CPU thread, and records the token IDs and normalized mean-pooled vectors.
