package powershell

import (
	"fmt"
	"os"
	"regexp"
)

var internetZone = regexp.MustCompile(`(?im)^[ \t]*ZoneId[ \t]*=[ \t]*0*[34][ \t\r]*$`)

// Downloaded reports a mark of the web that replacement would silently remove.
func Downloaded(path string) (bool, error) {
	data, err := os.ReadFile(path + ":Zone.Identifier")
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check profile download mark: %w", err)
	}
	return internetZone.Match(data), nil
}
