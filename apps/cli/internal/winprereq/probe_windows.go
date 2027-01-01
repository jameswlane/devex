//go:build windows

package winprereq

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// SystemProbe reads HKEY_LOCAL_MACHINE and PATH on this machine.
func SystemProbe() Probe {
	return Probe{ReadDWORD: readDWORD, WriteDWORD: writeDWORD, LookPath: exec.LookPath}
}

func readDWORD(key, value string) (uint32, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE)
	if err != nil {
		return 0, notExist(err)
	}
	defer func() { _ = k.Close() }()
	data, kind, err := k.GetIntegerValue(value)
	if err != nil {
		return 0, notExist(err)
	}
	if kind != registry.DWORD || data > math.MaxUint32 {
		return 0, fmt.Errorf("value has registry type %d, want REG_DWORD", kind)
	}
	return uint32(data), nil
}

func writeDWORD(key, value string, data uint32) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, key, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()
	return k.SetDWordValue(value, data)
}

// notExist marks a missing key or value so Check reports it as off.
func notExist(err error) error {
	if errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}

// gitDirs returns the folders that new terminals have on PATH, and the one that
// Git for Windows records for itself, which is there even when its user chose
// not to add it to PATH.
func gitDirs() []string {
	var dirs []string
	add := func(dir string) {
		// A relative entry would run whatever is in the current folder.
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, source := range []struct {
		root registry.Key
		key  string
	}{
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{registry.CURRENT_USER, "Environment"},
	} {
		for _, dir := range filepath.SplitList(readString(source.root, source.key, "Path")) {
			add(dir)
		}
	}
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		if install := readString(root, `SOFTWARE\GitForWindows`, "InstallPath"); install != "" {
			add(filepath.Join(install, "cmd"))
		}
	}
	return dirs
}

// readString returns a registry string with its %VARIABLES% expanded, or ""
// when it can't be read.
func readString(root registry.Key, key, value string) string {
	k, err := registry.OpenKey(root, key, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer func() { _ = k.Close() }()
	text, _, err := k.GetStringValue(value)
	if err != nil {
		return ""
	}
	if expanded, err := registry.ExpandString(text); err == nil {
		return expanded
	}
	return text
}
