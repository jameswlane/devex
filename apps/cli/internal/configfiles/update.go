package configfiles

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const keepChanged = "Keep %s: changed since DevEx copied it"

// Update describes a pass over the copies of an installed application.
type Update struct {
	Previous []types.ConfigFile
	// Copies, Matches and Problems let a preview identify paths without parsing output.
	Copies    []File
	Matches   []string
	Problems  []Problem
	Changed   bool
	Recovered bool
	Err       error
	applied   map[int]bool
}

type Problem struct {
	Destination string
	Detail      string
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

// unsaved reports whether a recorded copy is already in place, but the saved
// definition does not have its mapping, because an earlier run could not save it.
func (u *Update) unsaved(result Result, index int, m types.ConfigFile) bool {
	return u.applied[index] && previousCopy(result, m) != nil &&
		!slices.ContainsFunc(u.Previous, func(old types.ConfigFile) bool { return reflect.DeepEqual(old, m) })
}

// Mappings keeps the previous declaration for an unapplied destination. In
// particular a missing source must not turn a new destination into an old one.
func (u *Update) Mappings(requested []types.ConfigFile) []types.ConfigFile {
	var saved []types.ConfigFile
	handled := make(map[string]bool)
	for index := range u.applied {
		handled[destinationKey(requested[index].Destination)] = true
	}
	for i, m := range requested {
		key := destinationKey(m.Destination)
		if u.applied[i] {
			saved = append(saved, m)
		} else if old, ok := u.previous(key); ok && !handled[key] {
			saved = append(saved, old)
			handled[key] = true
		}
	}
	return saved
}

func (u *Update) appliedCopy(index int) {
	if u.applied == nil {
		u.applied = make(map[int]bool)
	}
	u.applied[index] = true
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
