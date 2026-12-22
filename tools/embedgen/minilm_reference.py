"""Generate the test vectors only. Usage and dependency versions in README.md."""

import hashlib
import json
from pathlib import Path
import sys

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer


def checked(path, expected):
    if hashlib.sha256(path.read_bytes()).hexdigest() != expected:
        raise ValueError(f"unexpected SHA-256 for {path}")
    return str(path)


def reference(directory):
    tokenizer = Tokenizer.from_file(checked(
        directory / "tokenizer.json",
        "be50c3628f2bf5bb5e3a7f17b1f74611b2561a3a27eeab05e5aa30f411572037",
    ))
    tokenizer.no_padding()
    tokenizer.enable_truncation(max_length=128)
    options = ort.SessionOptions()
    options.intra_op_num_threads = 1
    options.inter_op_num_threads = 1
    session = ort.InferenceSession(checked(
        directory / "onnx/model.onnx",
        "6fd5d72fe4589f189f8ebc006442dbb529bb7ce38f8082112682524616046452",
    ), sess_options=options, providers=["CPUExecutionProvider"])
    cases = [
        "Tiny.",
        "Why do messages keep getting delivered in the wrong order?",
        "Résumé RÉSUMÉ  新しい模型をテストします！",
        "SQLite WAL 🐈\n👩🏿‍💻 Use context.TODO, URLParse2, cache_v3 in \\foo.rs",
        "Z" * 101 + " test",
        "Café İSTANBUL 中文 Grüße naïve फ़िल्म русский язык",
        "file_" * 67,
        "while true { if should_terminate { break; } }",
    ]
    for text in cases:
        row = tokenizer.encode(text)
        inputs = {
            "input_ids": np.array([row.ids], dtype=np.int64),
            "attention_mask": np.array([row.attention_mask], dtype=np.int64),
            "token_type_ids": np.array([row.type_ids], dtype=np.int64),
        }
        pooled = session.run(None, inputs)[0][0].mean(axis=0)
        vec = pooled / np.linalg.norm(pooled)
        yield {"text": text, "ids": row.ids, "vec": [round(float(x), 6) for x in vec]}


if __name__ == "__main__":
    print(json.dumps(list(reference(Path(sys.argv[1]))), ensure_ascii=False))
