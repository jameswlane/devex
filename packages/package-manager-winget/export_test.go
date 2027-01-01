package main

import (
	"net/http"
	"time"
)

func UseStudioChannel(client *http.Client, url string) func() {
	oldClient, oldChannels := studioClient, studioChannels
	studioClient = client
	studioChannels = map[string]string{"2022": url + "/17", "2026": url + "/18"}
	return func() { studioClient, studioChannels = oldClient, oldChannels }
}

func UseStudioTimeout(limit time.Duration) func() {
	old := studioTimeout
	studioTimeout = limit
	return func() { studioTimeout = old }
}

// UseFakeExitCodes maps recorder fake exit statuses (0-255) to the HRESULTs
// winget returns, until the returned function restores the real mapping.
func UseFakeExitCodes(codes map[int]uint32) (restore func()) {
	fakeExitCodes = codes
	return func() { fakeExitCodes = nil }
}

// CheckBackend exposes the check for the computer's processor.
var CheckBackend = checkBackend

// HResult exposes the exit-status conversion for specs.
func HResult(err error) (uint32, bool) { return hresult(err) }

// UseInstallerDirectory redirects both installer executables to test doubles.
func UseInstallerDirectory(dir string) func() {
	original := locateInstaller
	locateInstaller = func() (string, error) { return dir, nil }
	return func() { locateInstaller = original }
}

// SetArchitectureForTesting replaces the processor of this PC.
func SetArchitectureForTesting(arch string) (restore func()) {
	old := architecture
	architecture = arch
	return func() { architecture = old }
}
