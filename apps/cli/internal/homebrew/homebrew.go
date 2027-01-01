// Package homebrew says whether Homebrew is on this computer, whether its own
// installer supports it, and what installing it changes.
package homebrew

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// App is the catalog application that installs Homebrew.
const App = types.HomebrewApp

// Website has Homebrew's own instructions.
const Website = "https://brew.sh"

// prefixes are the folders Homebrew supports: Macs with Apple silicon, Macs
// with an Intel processor, and Linux. The brew plugin looks in the same ones.
var prefixes = []string{"/opt/homebrew", "/usr/local", "/home/linuxbrew/.linuxbrew"}

// Find returns the folder that holds brew, or "". A terminal that started
// before Homebrew was installed doesn't have it on PATH.
var Find = find

func find() string {
	if path, err := exec.LookPath("brew"); err == nil {
		return filepath.Dir(path)
	}
	for _, prefix := range prefixes {
		dir := filepath.Join(prefix, "bin")
		if info, err := os.Stat(filepath.Join(dir, "brew")); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return dir
		}
	}
	return ""
}

// Present reports whether brew is on this computer.
func Present() bool { return Find() != "" }

// Problem says why Homebrew's own installer refuses this computer, or returns
// "".
var Problem = func() string {
	version := ""
	if types.CatalogOS() == "darwin" {
		version = macOSVersion()
	}
	return problem(types.CatalogOS(), types.CatalogArch(), version)
}

func problem(system, arch, version string) string {
	switch system {
	case "darwin":
		if arch != "arm64" {
			return "Homebrew's installer no longer supports Macs with an Intel processor"
		}
		major, _, _ := strings.Cut(version, ".")
		if number, err := strconv.Atoi(major); err == nil && number < 15 {
			return fmt.Sprintf("Homebrew's installer needs macOS 15 or later, and this Mac has %s", version)
		}
	case "linux":
		if arch != "amd64" && arch != "arm64" {
			return "Homebrew has no installer for this processor"
		}
	default:
		return "Homebrew is only for macOS and Linux"
	}
	return ""
}

var macOSVersion = sync.OnceValue(func() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
})

// SetForTesting replaces what this computer looks like until the returned
// function runs.
func SetForTesting(dir, problem string) (restore func()) {
	oldFind, oldProblem := Find, Problem
	Find, Problem = func() string { return dir }, func() string { return problem }
	return func() { Find, Problem = oldFind, oldProblem }
}

// Prefix is the folder where Homebrew's installer puts it on this system.
func Prefix() string {
	switch {
	case types.CatalogOS() != "darwin":
		return prefixes[2]
	case types.CatalogArch() == "arm64":
		return prefixes[0]
	}
	return prefixes[1]
}

// Fact is one line of the explanation before the question.
type Fact struct{ Title, Text string }

// Facts says what installing Homebrew changes here.
func Facts() []Fact {
	prefix := Prefix()
	source, changes, rights := "Homebrew's own package, signed by Homebrew and checked by Apple.",
		"Adds "+prefix+", which belongs to your account, and a file in /etc/paths.d, so that new terminals find it.",
		"macOS asks for an administrator's password once."
	if types.CatalogOS() != "darwin" {
		source, changes, rights = "Homebrew's own install script.",
			"Adds "+prefix+", which belongs to your account, and a line in your shell's startup file, so that new terminals find it.",
			"sudo asks for your password, to create that folder."
	}
	return []Fact{
		{"What it is", "A package manager that volunteers maintain. " + cmp.Or(map[string]string{"darwin": "Apple doesn't make it."}[types.CatalogOS()], "Your distribution doesn't make it.")},
		{"Comes from", source},
		{"Changes", changes},
		{"Rights", rights},
		{"Usage data", "Homebrew sends anonymous statistics. 'brew analytics off' stops that."},
		{"Undo", "Homebrew's own uninstall script: https://docs.brew.sh/FAQ#how-do-i-uninstall-homebrew"},
	}
}
