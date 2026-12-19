//go:build !windows

package private

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Mkdir creates the folder path, mode 0700.
func Mkdir(path string) error {
	return os.Mkdir(path, 0o700)
}

// MkdirAll creates path and any missing folders above it, mode 0700.
func MkdirAll(path string) error {
	return os.MkdirAll(path, 0o700)
}

// CreateNew creates the file path for writing, mode 0600, and fails if it
// already exists.
func CreateNew(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// WriteFile writes data to path, mode 0600. An existing file is removed
// first: overwriting it would keep its old mode, which may let others in.
func WriteFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := CreateNew(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Restrict makes an existing file, such as a socket, mode 0600.
func Restrict(path string) error {
	return os.Chmod(path, 0o600)
}

// Check returns an error unless only this user can open path: mode 0600
// for a file, 0700 for a folder.
func Check(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	want := os.FileMode(0o600)
	if fi.IsDir() {
		want = 0o700
	}
	if fi.Mode().Perm() != want {
		return fmt.Errorf("%s: mode %v, want %v", path, fi.Mode().Perm(), want)
	}
	return nil
}
