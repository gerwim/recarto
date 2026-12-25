//go:build !unix

package fileio

import "os"

// readFlags opens a verified regular file for reading.
const readFlags = os.O_RDONLY
