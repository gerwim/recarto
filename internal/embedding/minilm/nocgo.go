//go:build !cgo

package minilm

import "context"

// Recarto's release binaries already use cgo for parsing. Standalone
// consumers of internal/memory can still use the pure Go first pass.
type Model struct{}

func Default() *Model { return nil }

func (*Model) Embed(context.Context, string) []float32 { return nil }
