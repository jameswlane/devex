package main

import (
	"bufio"
	"bytes"
	"context"
	"debug/elf"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// targetOS is the platform the plugin installs for; tests override it.
var targetOS = runtime.GOOS

// librarySearchDirs are the standard Linux library directory globs checked for
// a declared runtime_deps shared library before falling back to ldconfig.
var librarySearchDirs = []string{
	"/lib/*-linux-gnu",
	"/usr/lib/*-linux-gnu",
	"/lib64",
	"/usr/lib64",
	"/lib",
	"/usr/lib",
}

// ldconfigPaths are where the loader-cache tool lives. It is called by absolute
// path because /sbin is not on a Debian user's PATH.
var ldconfigPaths = []string{"/sbin/ldconfig", "/usr/sbin/ldconfig"}

// nativeELFMachine is the ELF machine binaries run as on this host. A library
// built for another architecture does not satisfy native tools. Tests override it.
var nativeELFMachine = map[string]elf.Machine{
	"amd64":   elf.EM_X86_64,
	"386":     elf.EM_386,
	"arm64":   elf.EM_AARCH64,
	"arm":     elf.EM_ARM,
	"ppc64le": elf.EM_PPC64,
	"ppc64":   elf.EM_PPC64,
	"s390x":   elf.EM_S390,
	"riscv64": elf.EM_RISCV,
	"loong64": elf.EM_LOONGARCH,
}[runtime.GOARCH]

var (
	runtimeDepLibraryRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	runtimeDepPackageRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

type nativePackageManager struct {
	keys      []string
	binary    string
	buildArgs func(pkg string) []string
}

var supportedRuntimeDepManagers = []nativePackageManager{
	{
		keys:      []string{"apt", "apt-get"},
		binary:    "apt-get",
		buildArgs: func(pkg string) []string { return []string{"install", "-y", pkg} },
	},
	{
		keys:      []string{"dnf"},
		binary:    "dnf",
		buildArgs: func(pkg string) []string { return []string{"install", "-y", pkg} },
	},
	{
		keys:      []string{"zypper"},
		binary:    "zypper",
		buildArgs: func(pkg string) []string { return []string{"--non-interactive", "install", pkg} },
	},
}

func validateRuntimeDeps(deps []MiseRuntimeDep) error {
	for _, dep := range deps {
		if dep.Library == "" || !runtimeDepLibraryRegex.MatchString(dep.Library) || strings.Contains(dep.Library, "..") {
			return fmt.Errorf("invalid runtime_deps library %q", dep.Library)
		}
		if dep.OS != "" && dep.OS != "linux" && dep.OS != "darwin" && dep.OS != "windows" {
			return fmt.Errorf("invalid runtime_deps os %q for library %q", dep.OS, dep.Library)
		}
		if len(dep.Packages) == 0 {
			return fmt.Errorf("runtime_deps library %q must declare at least one package manager mapping", dep.Library)
		}
		for mgr, pkg := range dep.Packages {
			if !isKnownRuntimeDepManager(mgr) {
				return fmt.Errorf("unsupported runtime_deps package manager %q for library %q", mgr, dep.Library)
			}
			if pkg == "" || !runtimeDepPackageRegex.MatchString(pkg) || strings.Contains(pkg, "..") {
				return fmt.Errorf("invalid runtime_deps package %q for %s", pkg, mgr)
			}
		}
	}
	return nil
}

func isKnownRuntimeDepManager(name string) bool {
	for _, mgr := range supportedRuntimeDepManagers {
		for _, k := range mgr.keys {
			if k == name {
				return true
			}
		}
	}
	return false
}

func runtimeDepApplies(dep MiseRuntimeDep) bool {
	return dep.OS == "" || dep.OS == targetOS
}

func sharedLibraryInstalled(ctx context.Context, library string) bool {
	for _, dir := range librarySearchDirs {
		matches, _ := filepath.Glob(filepath.Join(dir, library))
		for _, path := range matches {
			if nativeLibrary(path) {
				return true
			}
		}
	}
	for _, path := range loaderCacheLibrary(ctx, library) {
		if nativeLibrary(path) {
			return true
		}
	}
	return false
}

// nativeLibrary reports whether path resolves to an ELF file for this host's
// architecture. A dangling symlink or a foreign-architecture copy does not count.
func nativeLibrary(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if strconv.IntSize == 64 && f.Class != elf.ELFCLASS64 {
		return false // for example Ubuntu's x32 libx32atomic1, which is EM_X86_64
	}
	return nativeELFMachine == elf.EM_NONE || f.Machine == nativeELFMachine
}

// loaderCacheLibrary lists paths in the dynamic loader cache for library, which
// also covers directories outside librarySearchDirs (such as /opt prefixes
// registered in /etc/ld.so.conf.d).
func loaderCacheLibrary(ctx context.Context, library string) []string {
	prefix := library + " "
	for _, ldconfig := range ldconfigPaths {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(cctx, ldconfig, "-p").Output()
		cancel()
		if err != nil {
			continue
		}
		var paths []string
		scanner := bufio.NewScanner(bytes.NewReader(out))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			if _, path, ok := strings.Cut(line, "=> "); ok {
				paths = append(paths, strings.TrimSpace(path))
			}
		}
		return paths
	}
	return nil
}

type resolvedRuntimeDep struct {
	library string
	manager string
	pkg     string
	args    []string
}

func resolveRuntimeDepPackage(dep MiseRuntimeDep) (resolvedRuntimeDep, bool) {
	for _, mgr := range supportedRuntimeDepManagers {
		var pkg string
		for _, k := range mgr.keys {
			if p := dep.Packages[k]; p != "" {
				pkg = p
				break
			}
		}
		if pkg == "" || !sdk.CommandExists(mgr.binary) {
			continue
		}
		return resolvedRuntimeDep{
			library: dep.Library,
			manager: mgr.binary,
			pkg:     pkg,
			args:    mgr.buildArgs(pkg),
		}, true
	}
	return resolvedRuntimeDep{}, false
}

// missingRuntimeDeps returns the deduplicated native packages that need to be
// installed on this host for deps.
func missingRuntimeDeps(ctx context.Context, deps []MiseRuntimeDep) ([]resolvedRuntimeDep, []string) {
	var missing []resolvedRuntimeDep
	var unavailable []string
	seenLib := make(map[string]bool)
	for _, dep := range deps {
		if !runtimeDepApplies(dep) || seenLib[dep.Library] {
			continue
		}
		seenLib[dep.Library] = true
		if targetOS == "linux" && sharedLibraryInstalled(ctx, dep.Library) {
			continue
		}
		resolved, ok := resolveRuntimeDepPackage(dep)
		if !ok {
			unavailable = append(unavailable, dep.Library)
			continue
		}
		missing = append(missing, resolved)
	}
	return missing, unavailable
}

// ensureRuntimeDeps installs any declared native runtime shared libraries
// missing on the current host before mise installs the requested tools.
func (m *MisePlugin) ensureRuntimeDeps(ctx context.Context, deps []MiseRuntimeDep, offline bool) error {
	if len(deps) == 0 {
		return nil
	}
	missing, unavailable := missingRuntimeDeps(ctx, deps)
	for _, lib := range unavailable {
		m.logger.Warning("%s was not found and no supported package manager is available; tools may fail to start until it is installed", lib)
	}
	for _, dep := range missing {
		m.logger.Printf("Installing %s (%s) with %s\n", dep.pkg, dep.library, dep.manager)
		err := sdk.ExecCommandWithContext(ctx, true, dep.manager, dep.args...)
		if err != nil && !offline && dep.manager == "apt-get" {
			// A fresh image can have empty package lists; refresh and retry once.
			if updateErr := sdk.ExecCommandWithContext(ctx, true, "apt-get", "update"); updateErr == nil {
				err = sdk.ExecCommandWithContext(ctx, true, dep.manager, dep.args...)
			}
		}
		if err != nil {
			return fmt.Errorf("install %s (%s): %w; run `sudo %s %s` and retry", dep.pkg, dep.library, err, dep.manager, strings.Join(dep.args, " "))
		}
		if targetOS == "linux" && !sharedLibraryInstalled(ctx, dep.library) {
			// The package can already be installed with its library broken, such as a dangling symlink.
			m.logger.Warning("%s is still missing after installing %s with %s; tools may fail to start until the package is reinstalled", dep.library, dep.pkg, dep.manager)
		}
	}
	return nil
}
