package syncwire

import (
	"encoding/json"
	"errors"
	"io"
)

// Decode reads one complete message. Reading through EOF catches malformed
// trailers, an interrupted gzip stream and a failed checksum even when the
// first JSON object decoded successfully.
func Decode[T any](r io.Reader, dst *T) error {
	dec := json.NewDecoder(r)
	var msg *T
	if err := dec.Decode(&msg); err != nil {
		return err
	}
	if msg == nil {
		return errors.New("empty sync message")
	}
	if err := dec.Decode(new(struct{})); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("multiple sync messages in request or response")
	}
	*dst = *msg
	return nil
}
