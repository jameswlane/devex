package configfiles

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// WithDestinations confines snapshot reads and restores just like a copy pass.
func WithDestinations(protected []string, run func(Destinations) error) error {
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	return run(Destinations{copyPass{home: home, root: root, guarded: guards(home, protected)}})
}

type Destinations struct{ copyPass }

func (d Destinations) checkedPath(path string) (string, error) {
	rel, err := relativeDestination(d.home, path)
	if err != nil {
		return "", err
	}
	return rel, checkResolved(d.root, d.home, rel, d.guarded)
}

// Read returns nil for an absent file, distinct from an empty file.
func (d Destinations) Read(path string) ([]byte, error) {
	rel, err := d.checkedPath(path)
	if err != nil {
		return nil, err
	}
	return d.existing(rel)
}

// Mode returns the permissions of a file, or zero when it is absent.
func (d Destinations) Mode(path string) (os.FileMode, error) {
	rel, err := d.checkedPath(path)
	if err != nil {
		return 0, err
	}
	info, err := d.root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Mode().Perm(), nil
}

// FinishInterrupted completes a copy that a killed run left half done, as the
// next install would, so that a snapshot never starts from that state. It
// reports whether there was one.
func (d Destinations) FinishInterrupted(app string) (bool, error) {
	record, err := loadRecords(d.home, app)
	if err != nil || record.Pending == nil {
		return false, err
	}
	_, err = d.loadForApply(app)
	return err == nil, err
}

// SetMode gives an existing file the permissions in mode.
func (d Destinations) SetMode(path string, mode os.FileMode) error {
	rel, err := d.checkedPath(path)
	if err != nil {
		return err
	}
	return d.root.Chmod(rel, mode)
}

// Restore puts a displaced original back by rename, including its permissions
// and timestamps. Other files are replaced atomically and get mode.
func (d Destinations) Restore(path, backup string, before []byte, mode os.FileMode, current []byte) error {
	rel, err := d.checkedPath(path)
	if err != nil {
		return err
	}
	recheck := func() error {
		data, err := d.existing(rel)
		if err != nil {
			return err
		}
		if (data == nil) != (current == nil) || !bytes.Equal(data, current) {
			return errDestinationChanged
		}
		return nil
	}
	if err := recheck(); err != nil {
		return err
	}
	if backup != "" {
		if !strings.HasPrefix(backup, path+".") || !strings.HasSuffix(backup, ".devex-bak") {
			return fmt.Errorf("unexpected backup for %s", path)
		}
		from, err := d.checkedPath(backup)
		if err != nil {
			return err
		}
		return d.root.Rename(from, rel)
	}
	if before == nil {
		err := d.root.Remove(rel)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := writeCopy(d.root, d.home, rel, "", before, recheck); err != nil {
		return err
	}
	return d.root.Chmod(rel, mode)
}
