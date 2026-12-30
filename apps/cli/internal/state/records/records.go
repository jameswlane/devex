// Package records keeps one JSON file per application in a folder below DevEx's
// state folder.
package records

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// Dir returns the folder for one kind of record in the state folder of the
// account that owns home.
func Dir(home, kind string) string {
	return filepath.Join(devexpaths.ForHome(home).State, kind)
}

func fileName(app string) string {
	return fmt.Sprintf("%x.json", sha256.Sum256([]byte(strings.ToLower(app))))
}

// open returns a root that access to dir can't leave, and dir relative to it.
// As root for another user, that is the home when dir is inside it, so that the
// user's symlinks can't lead out of it. Otherwise dir's own parent may be behind
// any symlink, as for the rest of the state folder.
func open(home, dir string) (*os.Root, string, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return nil, "", err
	}
	if rel, err := filepath.Rel(home, dir); user != nil && err == nil && filepath.IsLocal(rel) {
		root, err := os.OpenRoot(home)
		return root, rel, err
	}
	root, err := os.OpenRoot(filepath.Dir(dir))
	return root, filepath.Base(dir), err
}

// Load reads app's record in dir into record, and reports whether there is one.
func Load(home, dir, app string, record any) (bool, error) {
	root, rel, err := open(home, dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(filepath.Join(rel, fileName(app)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, record)
}

// Save replaces app's record in dir. Under sudo, the record and the folder it
// creates for it belong to the invoking user.
func Save(home, dir, app string, record any) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	root, rel, err := open(home, dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := homeowner.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return err
		}
		root, rel, err = open(home, dir)
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := homeowner.MkdirAllIn(root, rel, 0o700); err != nil {
		return err
	}
	// Replace via rename so a truncated file cannot lose the record.
	path := filepath.Join(rel, fileName(app))
	tmp := path + fmt.Sprintf(".%d.tmp", time.Now().UnixNano())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, writeErr := f.Write(data)
	var ownErr error
	if writeErr == nil {
		ownErr = homeowner.Own(f)
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, ownErr, closeErr); err != nil {
		return err
	}
	return root.Rename(tmp, path)
}

// Remove deletes app's record in dir, if there is one.
func Remove(home, dir, app string) error {
	root, rel, err := open(home, dir)
	if err == nil {
		defer func() { _ = root.Close() }()
		err = root.Remove(filepath.Join(rel, fileName(app)))
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
