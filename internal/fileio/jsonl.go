package fileio

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// Include the trailing newline in the maximum size. Both portable memory
// formats must be able to read back every line their exporters accept.
const maxJSONLineBytes = 4 << 20

func JSONLines(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxJSONLineBytes)
	return sc
}

// WriteJSONLine checks the encoded length, which can be much larger than
// the text fields after escaping. Reject the line before writing any of it.
func WriteJSONLine(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) >= maxJSONLineBytes {
		return fmt.Errorf("JSON line exceeds %d bytes including newline", maxJSONLineBytes)
	}
	data = append(data, '\n')
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
