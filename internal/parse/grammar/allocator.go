package grammar

/*
#include <stddef.h>

// Public API from tree_sitter/api.h, linked by go-tree-sitter.
extern void ts_set_allocator(
    void *(*)(size_t),
    void *(*)(size_t, size_t),
    void *(*)(void *, size_t),
    void (*)(void *)
);
*/
import "C"

// go-tree-sitter installs Go callbacks even for the default allocator.
// Each syntax-tree allocation then crosses C -> Go -> C and back. Recarto
// uses no custom allocators. Restore Tree-sitter's native libc defaults
// once, after the binding initializes and before any parser or query exists.
// The setting is process-wide. Never switch it during concurrent parsing.
func init() {
	C.ts_set_allocator(nil, nil, nil, nil)
}
