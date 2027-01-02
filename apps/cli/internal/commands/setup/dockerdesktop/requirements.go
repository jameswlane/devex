package dockerdesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"golang.org/x/text/encoding/unicode"
)

type Outcome int

const (
	// Warning covers checks that could not run and advice that blocks nothing.
	Warning Outcome = iota
	Passed
	Failed
)

type Check struct {
	Name    string
	Outcome Outcome
	Message string
}

func check(name string, ok bool, fix string) Check {
	if ok {
		return Check{name, Passed, "OK"}
	}
	return Check{name, Failed, fix}
}

func unknown(name string) Check { return Check{name, Warning, "Could not check " + name + "."} }

// administrator says beforehand that someone has to answer a prompt. The vendor
// plugin says it itself, because it knows whether this account needs one.
func administrator(provider, prompt string) []Check {
	if provider == types.InstallMethodVendor {
		return nil
	}
	return []Check{{"administrator", Warning, prompt}}
}

// CheckPrerequisites checks this computer for a Docker Desktop that provider
// installs.
func CheckPrerequisites(ctx context.Context, provider string) []Check {
	return host().check(ctx, provider)
}

func (p probes) check(ctx context.Context, provider string) []Check {
	if p.os != "darwin" && p.os != "windows" {
		return nil
	}
	arch := check("architecture", p.arch == "amd64" || p.arch == "arm64", "Use a 64-bit Intel, AMD or Arm computer.")
	if p.arch == "" {
		arch = unknown("architecture")
	}
	if p.os == "darwin" {
		out, err := p.run(ctx, "sw_vers", "-productVersion")
		major, _, _ := strings.Cut(strings.TrimSpace(string(out)), ".")
		n, parseErr := strconv.Atoi(major)
		version := unknown("macOS")
		if err == nil && parseErr == nil {
			version = check("macOS", n >= 14, "Update to macOS 14 or later in System Settings > General > Software Update.")
		}
		return append([]Check{version, arch}, administrator(provider, "Homebrew and the first start of Docker Desktop can ask for an administrator password.")...)
	}
	if p.arch == "arm64" {
		arch = Check{arch.Name, Warning, "Docker Desktop for Windows on Arm is in early access."}
	}
	return append(p.windowsChecks(ctx, arch), administrator(provider, "Windows asks for administrator approval during the install.")...)
}

// Collect nullable fields independently so one unavailable CIM class cannot
// turn the other results into failures.
const windowsQuery = `
$ErrorActionPreference = 'SilentlyContinue'
$os = Get-CimInstance Win32_OperatingSystem
$cs = Get-CimInstance Win32_ComputerSystem
$cpu = Get-CimInstance Win32_Processor | Select-Object -First 1
$vm = Get-CimInstance Win32_OptionalFeature -Filter "Name='VirtualMachinePlatform'"
@{Build=$os.BuildNumber; Product=$os.ProductType; Hypervisor=$cs.HypervisorPresent;
 Firmware=$cpu.VirtualizationFirmwareEnabled; Platform=$vm.InstallState;
 Restart=(Test-Path '` + rebootPath + `')} | ConvertTo-Json -Compress`

type windowsFacts struct {
	Build                         string
	Product, Platform             int
	Hypervisor, Firmware, Restart *bool
}

func (f windowsFacts) version() Check {
	const name = "Windows"
	if f.Product > 1 {
		return check(name, false, "Use Windows 10 or 11. Docker Desktop does not support Windows Server.")
	}
	build, err := strconv.Atoi(f.Build)
	if err != nil || f.Product == 0 {
		return unknown(name)
	}
	return check(name, build >= 19045 && (build < 22000 || build >= 22631), "Use Windows Update to install Windows 10 22H2 (19045) or Windows 11 23H2 (22631) or later.")
}

func (f windowsFacts) virtualization() Check {
	const name = "virtualization"
	for _, on := range []*bool{f.Hypervisor, f.Firmware} {
		if on != nil && *on {
			return check(name, true, "")
		}
	}
	if f.Hypervisor == nil || f.Firmware == nil {
		return unknown(name)
	}
	return check(name, false, "Enable CPU virtualization in BIOS/UEFI setup, then restart Windows.")
}

func (p probes) windowsChecks(ctx context.Context, arch Check) []Check {
	var facts windowsFacts
	if out, err := p.run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsQuery); err == nil {
		if json.Unmarshal(out, &facts) != nil {
			facts = windowsFacts{}
		}
	}
	wsl := p.wsl(ctx)
	results := []Check{facts.version(), arch, wsl}
	if wsl.Message != installWSL {
		const name = "Virtual Machine Platform"
		platform := unknown(name)
		// InstallState: 1 is enabled, 2 disabled, 3 absent and 4 unknown.
		if facts.Platform >= 1 && facts.Platform <= 3 {
			platform = check(name, facts.Platform == 1, "Turn on Virtual Machine Platform in Windows Features, then restart Windows.")
		}
		results = append(results, platform)
	}
	restart := unknown("pending restart")
	if facts.Restart != nil {
		restart = check(restart.Name, true, "")
		if *facts.Restart {
			// Any Windows update can leave this behind, so it blocks nothing.
			restart = Check{restart.Name, Warning, "Windows has a restart pending. Docker Desktop may not start until you restart it."}
		}
	}
	return append(results, facts.virtualization(), restart)
}

const installWSL = "Open a terminal with Run as administrator, run 'wsl --install --no-distribution', then restart Windows."
const updateWSL = "Run 'wsl --update' to install WSL 2.1.5 or later."

var versionPattern = regexp.MustCompile(`([0-9]+)\.([0-9]+)\.([0-9]+)`)

func (p probes) wsl(ctx context.Context) Check {
	const name = "WSL 2"
	out, err := p.run(ctx, "wsl.exe", "--version")
	if bytes.Contains(out, []byte{0}) {
		decoded, decodeErr := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewDecoder().Bytes(out)
		if decodeErr != nil {
			return unknown(name)
		}
		out = decoded
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.Is(err, exec.ErrNotFound):
		return check(name, false, installWSL)
	case !errors.As(err, &exit), bytes.Contains(out, []byte("Wsl/")):
		// Only an installed WSL names its error, such as Wsl/Service/0x8007274c.
		return unknown(name)
	case exit.ExitCode() == 1:
		return check(name, false, installWSL)
	default:
		// The WSL built into older Windows versions has no --version.
		return check(name, false, updateWSL)
	}
	first, _, _ := bytes.Cut(bytes.TrimSpace(out), []byte("\n"))
	version := versionPattern.FindSubmatch(first)
	if version == nil {
		return unknown(name)
	}
	for i, min := range []int{2, 1, 5} {
		n, err := strconv.Atoi(string(version[i+1]))
		if err != nil {
			return unknown(name)
		}
		if n != min {
			return check(name, n > min, updateWSL)
		}
	}
	return check(name, true, "")
}
