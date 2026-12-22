// Package minilm encodes one unpadded sentence at a time with the pinned,
// quantized all-MiniLM-L6-v2 model. It has no network or file dependencies.
package minilm

import _ "embed"

const (
	Revision = "1110a243fdf4706b3f48f1d95db1a4f5529b4d41"
	// ModelID covers tokenization, truncation, weights and pooling.
	ModelID = "all-MiniLM-L6-v2@" + Revision + "/int8/128/v1"
	Dim     = 384
)

//go:embed assets/LICENSE
var License string
