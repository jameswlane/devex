package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The functions in this file read Windows paths as text, so the rules can be
// tested on any system.

var (
	localFolder   = regexp.MustCompile(`^[A-Za-z]:\\`)
	invalidInPath = regexp.MustCompile("[\"<>|:\x00-\x1f]")
)

// cleanWindowsFolder returns the one spelling DevEx uses for a folder. ~ is the
// home folder.
func cleanWindowsFolder(raw, home string) (string, error) {
	folder := strings.ReplaceAll(raw, "/", `\`)
	if folder == "~" || strings.HasPrefix(folder, `~\`) {
		folder = home + folder[1:]
	}
	switch {
	case raw == "":
		return "", errors.New("an entry is empty")
	case strings.ContainsAny(raw, "*?"):
		return "", fmt.Errorf("%s has a wildcard; list each folder by its full path", raw)
	case strings.Contains(raw, "%") || strings.Contains(raw, "$"):
		return "", fmt.Errorf("%s has a variable; write the full path, or start with ~ for your home folder", raw)
	case !localFolder.MatchString(folder):
		return "", fmt.Errorf(`%s is not a full path on a local drive, such as C:\Code`, raw)
	}
	parts := []string{strings.ToUpper(folder[:2])}
	for _, part := range strings.Split(folder[3:], `\`) {
		switch {
		case part == "":
			continue
		case strings.TrimRight(part, ". ") != part || invalidInPath.MatchString(part):
			// Windows drops dots and spaces at the end of a name.
			return "", fmt.Errorf("%s is not a valid path: check %q", raw, part)
		}
		parts = append(parts, part)
	}
	if len(parts) == 1 {
		return parts[0] + `\`, nil
	}
	return strings.Join(parts, `\`), nil
}

// guardedFolder is a folder that must not be excluded, and neither may a folder
// that contains it. With inside, the folders in it are refused as well.
type guardedFolder struct {
	path, what string
	inside     bool
}

// guardedFolders lists the folders that hold Windows, programs and everything
// that comes from the internet.
func guardedFolders(home string) []guardedFolder {
	guarded := []guardedFolder{{path: home, what: "your home folder"}}
	if i := strings.LastIndex(home, `\`); i > 0 {
		guarded = append(guarded, guardedFolder{home[:i] + `\Public`, "the folder that all users share", true})
	}
	add := func(what string, paths ...string) {
		for _, path := range paths {
			if path, err := cleanWindowsFolder(path, home); err == nil {
				guarded = append(guarded, guardedFolder{path, what, true})
			}
		}
	}
	add("a system folder", `C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`, `C:\ProgramData`,
		os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramW6432"), os.Getenv("ProgramData"))
	add("the temp folder", home+`\AppData\Local\Temp`, os.Getenv("TEMP"), os.Getenv("TMP"))
	add("the downloads folder", home+`\Downloads`, downloadsFolder())
	return guarded
}

// refuseFolder says why folder must not be excluded from scanning.
func refuseFolder(folder, home string) error {
	if len(folder) <= 3 {
		return fmt.Errorf("%s is a whole drive", folder)
	}
	for _, guarded := range guardedFolders(home) {
		switch {
		case strings.EqualFold(folder, guarded.path):
			return fmt.Errorf("%s is %s", folder, guarded.what)
		case inWindowsFolder(guarded.path, folder):
			return fmt.Errorf("%s contains %s (%s)", folder, guarded.what, guarded.path)
		case guarded.inside && inWindowsFolder(folder, guarded.path):
			return fmt.Errorf("%s is in %s (%s)", folder, guarded.what, guarded.path)
		}
	}
	// The home folder of another user is next to this one.
	if i := strings.LastIndex(home, `\`); i > 0 && strings.EqualFold(folder[:strings.LastIndex(folder, `\`)], home[:i]) {
		return fmt.Errorf("%s is a home folder", folder)
	}
	// Downloads and temp folders can also be on another drive.
	for _, part := range strings.Split(folder, `\`) {
		if slices.Contains([]string{"temp", "tmp", "downloads"}, strings.ToLower(part)) {
			return fmt.Errorf("%s is a downloads or temp folder, or is in one", folder)
		}
	}
	return nil
}

func inWindowsFolder(path, folder string) bool {
	path, folder = strings.ToLower(path), strings.ToLower(folder)
	return strings.HasPrefix(path, strings.TrimSuffix(folder, `\`)+`\`)
}

// realFolder returns where an existing folder really is. Specs replace it.
var realFolder = finalFolder

var errNoFolder = errors.New("the folder doesn't exist")

// checkRealFolder refuses a link, because the rules were checked for its own
// path and not for the folder it leads to.
func checkRealFolder(folder string) error {
	real, err := realFolder(folder)
	if err != nil {
		return err
	}
	if !strings.EqualFold(real, folder) {
		return fmt.Errorf("%s leads to %s; list that folder instead", folder, real)
	}
	return nil
}
