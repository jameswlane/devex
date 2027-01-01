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

// expandProfile replaces a variable at the start of path. Some depend on the
// account, which may not be the one that runs DevEx. home can start with one of
// the others, which are the same for every account.
func expandProfile(path, home string) string {
	for _, variables := range []map[string]string{
		{"%USERPROFILE%": home, "%LOCALAPPDATA%": home + `\AppData\Local`, "%APPDATA%": home + `\AppData\Roaming`},
		{"%SystemDrive%": os.Getenv("SystemDrive"), "%SystemRoot%": os.Getenv("SystemRoot"), "%windir%": os.Getenv("SystemRoot")},
	} {
		for variable, folder := range variables {
			if folder != "" && len(path) >= len(variable) && strings.EqualFold(path[:len(variable)], variable) {
				path = folder + path[len(variable):]
				break
			}
		}
	}
	return path
}

// guardedFolder is a folder that must not be excluded, and neither may a folder
// that contains it. With inside, the folders in it are refused as well.
type guardedFolder struct {
	path, what string
	inside     bool
}

// windowsAccount has the folders of one account that DevEx must not exclude.
type windowsAccount struct {
	// Each can start with a variable such as %SystemDrive% or %USERPROFILE%.
	home            string
	downloads, temp []string
}

// otherAccounts returns the accounts of this computer. An administrator can run
// DevEx for someone who works without administrator rights. Specs replace it.
var otherAccounts = windowsAccounts

// guardedFolders lists the folders that hold Windows, programs and everything
// that comes from the internet.
func guardedFolders(home string) []guardedFolder {
	var guarded []guardedFolder
	add := func(what, home string, inside bool, paths ...string) {
		for _, path := range paths {
			path, err := cleanWindowsFolder(expandProfile(path, home), home)
			if err != nil {
				continue
			}
			guarded = append(guarded, guardedFolder{path, what, inside})
			// The folder can be a link, and its path can have short names.
			if resolved, err := realFolder(path); err == nil && !strings.EqualFold(resolved, path) {
				guarded = append(guarded, guardedFolder{resolved, what, inside})
			}
		}
	}
	add("your home folder", home, false, home)
	if i := strings.LastIndex(home, `\`); i > 0 {
		add("the folder that all users share", home, true, home[:i]+`\Public`)
	}
	add("a system folder", home, true, `C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`, `C:\ProgramData`,
		os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramW6432"), os.Getenv("ProgramData"))
	mine := windowsAccount{home: home, downloads: []string{downloadsFolder()}, temp: []string{os.Getenv("TEMP"), os.Getenv("TMP")}}
	for _, account := range append([]windowsAccount{mine}, otherAccounts()...) {
		add("a home folder", account.home, false, account.home)
		add("the temp folder", account.home, true, append(account.temp, account.home+`\AppData\Local\Temp`)...)
		add("the downloads folder", account.home, true, append(account.downloads, account.home+`\Downloads`)...)
	}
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
	resolved, err := realFolder(folder)
	if err != nil {
		return err
	}
	if !strings.EqualFold(resolved, folder) {
		return fmt.Errorf("%s leads to %s; list that folder instead", folder, resolved)
	}
	return nil
}
