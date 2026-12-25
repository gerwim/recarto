//go:build !retrieval_eval

package graph

import "context"

// Compiles away outside the local evaluation build.
func traceSearch(context.Context, string, any) {}
