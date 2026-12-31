package configfiles

import (
	"fmt"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const keepChanged = "Keep %s: changed since DevEx copied it"

// Update describes a pass over the copies of an installed application.
type Update struct {
	Previous []types.ConfigFile
	Changed  bool
	Err      error
	applied  map[string]bool
	prepare  func() error
}

func destinationKey(path string) string {
	if expanded, err := Expand(path); err == nil {
		return expanded
	}
	return path
}

func (u *Update) previous(path string) (types.ConfigFile, bool) {
	for _, m := range u.Previous {
		if destinationKey(m.Destination) == path {
			return m, true
		}
	}
	return types.ConfigFile{}, false
}

// Mappings keeps the previous declaration for an unapplied destination. In
// particular a missing source must not turn a new destination into an old one.
func (u *Update) Mappings(requested []types.ConfigFile) []types.ConfigFile {
	var saved []types.ConfigFile
	for _, m := range requested {
		key := destinationKey(m.Destination)
		if u.applied[key] {
			saved = append(saved, m)
		} else if old, ok := u.previous(key); ok {
			saved = append(saved, old)
		}
	}
	return saved
}

func (u *Update) appliedCopy(path string) {
	if u.applied == nil {
		u.applied = make(map[string]bool)
	}
	u.applied[path] = true
}

// keep protects edits, deletions and files which already belonged to the user
// when the application was installed.
func (u *Update) keep(file File, recorded *File, missing bool, emit func(string)) bool {
	if u == nil {
		return false
	}
	message := keepChanged
	switch {
	case recorded == nil:
		if _, known := u.previous(file.Destination); missing || !known {
			return false
		}
		message = "Keep %s: not copied by DevEx"
	case recorded.SHA256 == file.SHA256:
		return true
	case missing:
		message = "Keep %s: deleted since DevEx copied it"
	}
	if emit != nil {
		emit(fmt.Sprintf(message, file.Destination))
	}
	return true
}

func (u *Update) beforeWrite() error {
	if u == nil || u.prepare == nil {
		return nil
	}
	if err := u.prepare(); err != nil {
		return fmt.Errorf("prepare managed-file record: %w", err)
	}
	u.prepare = nil
	return nil
}
