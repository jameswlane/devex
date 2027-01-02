package fs

import (
	"errors"
	"os"
	"path/filepath"
)

// WriteFileAtomic replaces path in one step, so a reader never sees half a file.
// Only the user can read it, because cached settings may be private.
func WriteFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cache-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // finds nothing after the rename

	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
