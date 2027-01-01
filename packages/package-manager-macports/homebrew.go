package main

import (
	"fmt"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// brewPaths are Homebrew's install locations on macOS, which an elevated
// plugin's PATH leaves out.
var brewPaths = []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"}

const homebrewWarning = "Warning: Homebrew is installed too. MacPorts and Homebrew can install the same commands and libraries, " +
	"and the order of PATH decides which one is used. DevEx does not change PATH. It shows this warning only once."

// warnAboutHomebrew prints the warning unless an earlier install showed it. The
// returned function records that it was shown. Call it after the install
// succeeds: macOS drops the output of an elevated command that fails. For the
// same reason the warning goes to stdout, as stderr is dropped on success.
func warnAboutHomebrew() (shown func()) {
	nothing := func() {}
	if _, ok := findExecutable("brew", brewPaths); !ok {
		return nothing
	}
	marker, err := homebrewMarker()
	if err == nil && sdk.FileExists(marker) {
		return nothing
	}
	fmt.Println(homebrewWarning)
	if err != nil {
		return nothing
	}
	return func() {
		// Without the marker, the next install only shows the warning again.
		if os.MkdirAll(filepath.Dir(marker), 0o700) == nil {
			_ = os.WriteFile(marker, nil, 0o600)
		}
	}
}

// homebrewMarker returns the file that records the warning. An elevated plugin
// uses root's own home, so it leaves no root-owned files in the user's.
func homebrewMarker() (string, error) {
	paths, err := sdk.ResolvePaths()
	if resolver := sdk.NewPrivilegeResolver(); resolver.Elevated {
		root, userErr := resolver.CurrentUser()
		if userErr != nil {
			return "", userErr
		}
		paths, err = sdk.PathsForHome(root.HomeDir), nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.State, "package-manager-macports", "homebrew-warning-shown"), nil
}
