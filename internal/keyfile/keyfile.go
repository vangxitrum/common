// Package keyfile writes key and certificate files the one safe way: never over
// an existing file, with the mode set explicitly, and removed again if the
// write does not complete.
//
// jwt and tlsconfig/certgen both write keys; this is the code they share, so a
// fix to how a key reaches the disk is made once.
package keyfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ErrExists is returned, wrapped, when the target file already exists.
var ErrExists = errors.New("refusing to overwrite a key")

// WriteNew writes data to path, which must not already exist, creating dir
// with mode 0700 if it does not exist.
//
// A failed write removes the file, so a failure never leaves a truncated key
// that a later load would refuse to parse. An existing file is never replaced:
// it may be the only copy of a key that is still in use.
func WriteNew(dir, path string, data []byte, perm os.FileMode) (err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists; %w", path, ErrExists)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	// The umask applies at create time; set the mode explicitly so the file is
	// what the caller asked for whatever the process umask is.
	if err := f.Chmod(perm); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Exists reports whether path exists, for a caller that must refuse before it
// writes the first of several files.
func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
