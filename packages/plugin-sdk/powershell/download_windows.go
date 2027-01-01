package powershell

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"

	"golang.org/x/sys/windows"
)

var internetZone = regexp.MustCompile(`(?im)^[ \t]*ZoneId[ \t]*=[ \t]*0*[34][ \t\r]*$`)

// Downloaded reports a mark of the web that replacement would silently remove.
func Downloaded(path string) (bool, error) {
	data, err := readStream(path, "Zone.Identifier")
	// A drive without named streams, such as exFAT, calls the name invalid. It can't hold a mark.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, windows.ERROR_INVALID_NAME) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check profile download mark: %w", err)
	}
	return internetZone.Match(data), nil
}

// readStream reads a named stream of a file, which os.Root and os.DirFS refuse to open.
func readStream(path, name string) ([]byte, error) {
	stream := path + ":" + name
	handle, err := windows.Open(stream, windows.O_RDONLY, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: stream, Err: err}
	}
	file := os.NewFile(uintptr(handle), stream)
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}
