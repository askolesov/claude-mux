// Package fsutil writes files whole or not at all: state files, installed
// backends, downloads and updates all go through it.
package fsutil

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// WriteFile makes path anew: write fills a new file beside it, which then
// takes its place by rename. If write or anything after it fails, path is
// left as it was. Never a file rewritten in place: a crash halfway would
// leave half a state file, and macOS kills a binary whose code signature
// went stale. The new file reaches the disk before the rename, and the
// rename before WriteFile returns, so a power cut leaves the old file or the
// new one, never an empty one. The directory must exist.
func WriteFile(path string, mode os.FileMode, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone already after the rename
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir writes dir's entries to the disk, a rename among them. Windows
// can't open a directory for that, and its renames need no sync.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// WriteBytes makes path anew with data, by WriteFile.
func WriteBytes(path string, mode os.FileMode, data []byte) error {
	return WriteFile(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// CopyFile puts a copy of src at dst, by WriteFile.
func CopyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return WriteFile(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}
