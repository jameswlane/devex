// Package homebrew says whether Homebrew is on this computer, whether its own
// installer supports it, and what installing it changes.
package homebrew

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// App is the catalog application that installs Homebrew.
const App = types.HomebrewApp

// IsApp reports whether name is the application that installs Homebrew. A
// configuration can define it in another case.
func IsApp(name string) bool { return strings.EqualFold(strings.TrimSpace(name), App) }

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

const defaultVersionTimeout = 5 * time.Second

var (
	versionProbeTimeout = defaultVersionTimeout
	isElevated          = func() bool { return runtime.GOOS != "windows" && os.Geteuid() == 0 }
	invokingUser        = homeowner.InvokingUser
	runAsInvokingUser   = homeowner.Run
)

// Version returns the installed Homebrew version, or "" when brew is absent,
// cannot be run safely without root, or times out. Under sudo it uses the
// invoking-user path so a user-owned prefix is never executed as root; pure
// root returns "" instead of executing brew.
func Version(ctx context.Context) string {
	dir := Find()
	if dir == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()

	if isElevated() {
		user, err := invokingUser()
		if err != nil || user == nil {
			return ""
		}
		var out bytes.Buffer
		err = runAsInvokingUser(probeCtx, homeowner.Command{
			Name: staticBrewCommand(dir),
			Args: []string{"--version"},
		}, sdk.OperationIO{Stdout: &out, Stderr: &out})
		if err != nil {
			return ""
		}
		return parseVersion(out.String())
	}

	var cmd *exec.Cmd
	switch dir {
	case "/opt/homebrew/bin":
		cmd = exec.CommandContext(probeCtx, "/opt/homebrew/bin/brew", "--version")
	case "/usr/local/bin":
		cmd = exec.CommandContext(probeCtx, "/usr/local/bin/brew", "--version")
	case "/home/linuxbrew/.linuxbrew/bin":
		cmd = exec.CommandContext(probeCtx, "/home/linuxbrew/.linuxbrew/bin/brew", "--version")
	default:
		cmd = exec.CommandContext(probeCtx, "brew", "--version")
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return parseVersion(string(output))
}

func staticBrewCommand(dir string) string {
	switch dir {
	case "/opt/homebrew/bin":
		return "/opt/homebrew/bin/brew"
	case "/usr/local/bin":
		return "/usr/local/bin/brew"
	case "/home/linuxbrew/.linuxbrew/bin":
		return "/home/linuxbrew/.linuxbrew/bin/brew"
	default:
		return "brew"
	}
}

func parseVersion(output string) string {
	for line := range strings.Lines(output) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "Homebrew") {
			return fields[1]
		}
	}
	return ""
}

// Problem says why Homebrew's own installer refuses this computer, or returns
// "".
var Problem = func() string {
	if types.CatalogOS() != "darwin" {
		return problem(types.CatalogOS(), types.CatalogArch(), "")
	}
	return cmp.Or(problem("darwin", types.CatalogArch(), macOSVersion()), packageProblem())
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

// Receipt is the name under which macOS remembers Homebrew's package. Homebrew
// decides with adminChoice which account it belongs to, where an administrator
// made that file, and otherwise takes the account on the Mac's own screen.
const (
	receipt     = "sh.brew.homebrew"
	adminChoice = "/var/tmp/.homebrew_pkg_user.plist"
)

// packageProblem is the answer of readPackageProblem at the first question.
var packageProblem = sync.OnceValue(readPackageProblem)

// checkPackage looks again, right before the package runs.
var checkPackage = readPackageProblem

// CheckInstall returns an error when installing name now would give Homebrew to
// another account than the one that agreed to it: somebody else may have logged
// in on the Mac's screen since. It is nil for any other application.
func CheckInstall(name string) error {
	if !IsApp(name) || Present() {
		return nil
	}
	if reason := cmp.Or(Problem(), checkPackage()); reason != "" {
		return fmt.Errorf("DevEx can't install Homebrew here: %s", reason)
	}
	return nil
}

// readPackageProblem says why Homebrew's package would not give this account a
// Homebrew, although this Mac supports it.
func readPackageProblem() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	known := exec.CommandContext(ctx, "/usr/sbin/pkgutil", "--pkg-info", receipt).Run() == nil
	// Its installer ignores a file that anyone can read, but DevEx leaves each one alone.
	_, err := os.Lstat(adminChoice)
	managed := err == nil
	screen, _ := exec.CommandContext(ctx, "/usr/bin/stat", "-f", "%Su", "/dev/console").Output()
	return ownerProblem(known, managed, strings.TrimSpace(string(screen)), accountName())
}

func ownerProblem(known, managed bool, screen, account string) string {
	switch {
	case known:
		return "macOS still lists Homebrew's package as installed, but brew is gone. Run 'sudo pkgutil --forget " + receipt + "', then try again"
	case managed:
		return adminChoice + " already chooses which account Homebrew belongs to; ask this Mac's administrator"
	case screen == "" || screen == "root" || screen == "loginwindow" || screen == "_mbsetupuser":
		return "Homebrew's package sets it up for the account that is logged in on the Mac's own screen, and nobody is"
	case account != "" && screen != account:
		return fmt.Sprintf("Homebrew's package sets it up for the account that is logged in on the Mac's own screen, which is %s and not %s", screen, account)
	}
	return ""
}

// accountName is the account DevEx works for, also behind sudo.
func accountName() string {
	if invoking, err := sdk.InvokingUser(); err == nil && invoking != nil {
		return invoking.Username
	}
	if current, err := user.Current(); err == nil {
		return current.Username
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
	oldFind, oldProblem, oldCheck := Find, Problem, checkPackage
	Find, Problem, checkPackage = func() string { return dir }, func() string { return problem }, func() string { return "" }
	return func() { Find, Problem, checkPackage = oldFind, oldProblem, oldCheck }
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
