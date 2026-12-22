package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"github.com/gerwim/recarto/internal/memory"
)

// SyncOnSessionStart imports a changed team snapshot. Missing files are
// normal and callers may ignore errors without leaving a partial import.
func SyncOnSessionStart(ctx context.Context, eng *memory.Engine, repoRoot string) (int, error) {
	f, err := Open(repoRoot)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	return syncFrom(ctx, eng, f)
}

// Hash the file without keeping it in memory. An unchanged snapshot needs
// no parsing or write lock. For changed files, verify the bytes we applied
// against the initial digest before committing in case of an in-place edit.
func syncFrom(ctx context.Context, eng *memory.Engine, r io.ReadSeeker) (int, error) {
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx, r}); err != nil {
		return 0, err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	stats, err := eng.ImportSnapshot(ctx, digest, func(accept func(memory.ImportMemory) error) error {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return err
		}
		h.Reset()
		if err := scan(ctx, io.TeeReader(r, h), accept); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return errors.New("snapshot changed during import")
		}
		return nil
	})
	return stats.Inserted, err
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(buf)
}
