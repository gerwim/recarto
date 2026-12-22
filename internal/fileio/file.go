// Package fileio reads and replaces regular files within an open directory.
package fileio

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// inspect rejects links, devices and subdirectory traversal. Callers must
// open the intended parent directory first.
func inspect(dir *os.Root, name string) (os.FileInfo, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, &fs.PathError{Op: "inspect", Path: name, Err: fs.ErrInvalid}
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file: %w", name, fs.ErrInvalid)
	}
	return info, nil
}

// OpenRegular checks the opened file against its original directory entry.
// If expected is provided, the file must also match that prior version.
func OpenRegular(dir *os.Root, name string, expected os.FileInfo) (*os.File, error) {
	f, _, err := openRegular(dir, name, expected)
	return f, err
}

func openRegular(dir *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	before, err := inspect(dir, name)
	if err != nil {
		return nil, nil, err
	}
	f, err := dir.OpenFile(name, readFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && (!sameVersion(before, info) || (expected != nil && !sameVersion(expected, info))) {
		err = fmt.Errorf("%s changed before reading", name)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func sameVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Replace publishes a private file only after write, sync and close succeed.
// The temporary file is in the destination directory so no cross-device copy
// is needed. A changed destination or cancelled operation aborts the rename.
func Replace(ctx context.Context, dir *os.Root, name string, write func(io.Writer) error) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := inspect(dir, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	tmp := ".recarto-" + rand.Text() + ".tmp"
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	published := false
	defer func() {
		if !published {
			_ = dir.Remove(tmp)
		}
	}()

	info, err := finish(ctx, f, write)
	if err != nil {
		return nil, err
	}
	current, err := inspect(dir, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if (before == nil) != (current == nil) || (before != nil && !sameVersion(before, current)) {
		return nil, fmt.Errorf("%s changed during export", name)
	}
	tempInfo, err := inspect(dir, tmp)
	if err != nil {
		return nil, err
	}
	if !sameVersion(info, tempInfo) {
		return nil, fmt.Errorf("temporary file changed during export")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := dir.Rename(tmp, name); err != nil {
		return nil, err
	}
	published = true
	return info, nil
}

func finish(ctx context.Context, f *os.File, write func(io.Writer) error) (info os.FileInfo, err error) {
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	if err := write(f); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	return f.Stat()
}
