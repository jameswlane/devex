package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// readUserPath returns the PATH saved for the current Windows user, with any
// %VARS% left as they are; tests replace it.
var readUserPath = savedUserPath

var unsafeRecordName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// userPathRecord is the file that lists, one per line, the entries an item's
// install script added to the user PATH. Catalog uninstall commands read it, so
// they can tell the installer's entry from one that was already there.
func userPathRecord(item string) (string, error) {
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.State, "user-path", unsafeRecordName.ReplaceAllString(item, "_")+".txt"), nil
}

// recordUserPath reads the user PATH just before a Windows install script runs.
// The returned function records what the script added, also when it failed.
func (p *CurlpipePlugin) recordUserPath(r resolvedCurlpipe) func() {
	if targetOS != "windows" || !r.userScope {
		return func() {}
	}
	before, err := readUserPath()
	if err != nil {
		p.logger.Warning("could not read the user PATH; uninstalling %s will leave its PATH entry: %v", r.id, err)
		return func() {}
	}
	return func() {
		if err := recordAddedEntries(r.id, before); err != nil {
			p.logger.Warning("could not record the PATH entries of %s; uninstalling it will leave them: %v", r.id, err)
		}
	}
}

func recordAddedEntries(item, before string) error {
	after, err := readUserPath()
	if err != nil {
		return err
	}
	existing := strings.Split(before, ";")
	var added []string
	for _, entry := range strings.Split(after, ";") {
		if entry != "" && !slices.Contains(existing, entry) {
			added = append(added, entry)
		}
	}
	if len(added) == 0 {
		return nil
	}
	record, err := userPathRecord(item)
	if err != nil {
		return err
	}
	// A reinstall finds its entry in place, so keep what an earlier one recorded.
	data, err := os.ReadFile(record)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var lines []string
	for _, line := range append(strings.Split(string(data), "\n"), added...) {
		if line != "" && !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o750); err != nil {
		return err
	}
	return os.WriteFile(record, []byte(strings.Join(lines, "\n")+"\n"), 0o600) // #nosec G703 -- DevEx's own record file, named after the validated item
}
