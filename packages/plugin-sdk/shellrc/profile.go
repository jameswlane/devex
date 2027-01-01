package shellrc

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

const (
	utf8BOM = "\xef\xbb\xbf"
	utf16LE = "\xff\xfe"
	utf16BE = "\xfe\xff"
)

type rcFile struct {
	Dialect
	path               string
	original           []byte
	exists             bool
	text, bom, newline string
}

func load(path string) (rcFile, error) {
	// The startup file's name selects the dialect even for dotfile-manager links.
	f := rcFile{path: path, Dialect: ForPath(path), newline: "\n"}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		f.path = target
	}
	data, err := os.ReadFile(f.path)
	if err != nil && !os.IsNotExist(err) {
		return f, err
	}
	f.original, f.exists, f.text = data, err == nil, string(data)
	if f.ps {
		if err := f.decode(); err != nil {
			return f, fmt.Errorf("read %s: %w", path, err)
		}
	}
	return f, nil
}

func (f *rcFile) decode() error {
	switch {
	case strings.HasPrefix(f.text, utf16LE+"\x00\x00"), strings.HasPrefix(f.text, "\x00\x00"+utf16BE):
		return fmt.Errorf("UTF-32 profiles are unsupported")
	case f.text == "", strings.HasPrefix(f.text, utf8BOM):
		f.bom = utf8BOM
		f.text = strings.TrimPrefix(f.text, utf8BOM)
		if !utf8.ValidString(f.text) {
			return fmt.Errorf("invalid UTF-8 profile")
		}
	case strings.HasPrefix(f.text, utf16LE), strings.HasPrefix(f.text, utf16BE):
		f.bom = f.text[:2]
		units := make([]uint16, (len(f.original)-2)/2)
		order := f.order()
		for i := range units {
			units[i] = order.Uint16(f.original[2+i*2:])
		}
		f.text = string(utf16.Decode(units))
		if f.encode(f.text) != string(f.original) {
			return fmt.Errorf("invalid UTF-16 profile (odd length or unpaired surrogate)")
		}
	}
	if strings.Count(f.text, "\r\n")*2 >= strings.Count(f.text, "\n") {
		f.newline = "\r\n"
	}
	return nil
}

func (f rcFile) order() binary.ByteOrder {
	if f.bom == utf16BE {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

func (f rcFile) encode(text string) string {
	if f.bom != utf16LE && f.bom != utf16BE {
		return f.bom + text
	}
	units := utf16.Encode([]rune(text))
	data := make([]byte, 2+len(units)*2)
	copy(data, f.bom)
	order := f.order()
	for i, unit := range units {
		order.PutUint16(data[2+i*2:], unit)
	}
	return string(data)
}

// replaceMode returns the mode of the file that replaces this one. It fails for
// a file that Windows won't replace, and for a profile with a download mark,
// which replacing the file would lose.
func (f rcFile) replaceMode() (os.FileMode, error) {
	if !f.exists {
		return 0600, nil
	}
	info, err := os.Stat(f.path)
	if err != nil {
		return 0, err
	}
	mode := info.Mode().Perm()
	if runtime.GOOS == "windows" && mode&0200 == 0 {
		return 0, fmt.Errorf("%s is read-only: %w", f.path, os.ErrPermission)
	}
	if f.ps {
		marked, err := powershell.Downloaded(f.path)
		if err != nil {
			return 0, err
		}
		if marked {
			return 0, fmt.Errorf("refusing to replace downloaded profile %s. Review it before running Unblock-File -LiteralPath %s", f.path, powershell.Quote(f.path))
		}
	}
	return mode, nil
}

func (f rcFile) save(text string) error {
	mode, err := f.replaceMode()
	if err != nil {
		return err
	}
	return write(f.path, f.original, f.exists, mode, f.encode(text))
}
