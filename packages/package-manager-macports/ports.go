package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// portPaths is where MacPorts' installer puts port. It comes before PATH,
// because an elevated plugin gets a PATH without /opt/local/bin, and both runs
// must use the same MacPorts.
var portPaths = []string{"/opt/local/bin/port"}

const errMissingPort = "MacPorts is not installed: port was not found in /opt/local/bin or on PATH; " +
	"DevEx does not install MacPorts, so get the installer for your macOS version from https://www.macports.org/install.php. " +
	"After a macOS upgrade, MacPorts needs the version for the new macOS too: see https://trac.macports.org/wiki/Migration"

// findPort returns the path of MacPorts' port command.
func findPort() (string, error) {
	if path, ok := findExecutable("port", portPaths); ok {
		return path, nil
	}
	return "", fmt.Errorf("%s", errMissingPort)
}

// findExecutable looks at the fixed paths first, then at PATH.
func findExecutable(name string, paths []string) (string, bool) {
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path, true
		}
	}
	path, err := exec.LookPath(name)
	return path, err == nil
}

// portSpec is a port and the variants that are part of its name in DevEx, such
// as vim+python312. The form has no space, so the CLI keeps it as one package.
type portSpec struct {
	name     string
	variants []string // sorted, without the +
}

// portSpecPattern takes the longest run of +variant at the end as variants, so
// a port may have a + in its own name, such as dvd+rw-tools.
var portSpecPattern = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.+-]*?)((?:\+[A-Za-z_][A-Za-z0-9_.]*)*)$`)

// portExpressions are the words port reads as a set of ports or as an operator:
// port uninstall installed removes every port.
var portExpressions = []string{
	"all", "current", "installed", "uninstalled", "active", "inactive", "actinact", "leaves", "rleaves",
	"outdated", "obsolete", "requested", "unrequested", "and", "or", "not",
}

func parsePortSpec(pkg string) (portSpec, error) {
	match := portSpecPattern.FindStringSubmatch(pkg)
	if match == nil {
		return portSpec{}, fmt.Errorf("invalid MacPorts port %q: use a port name with its variants attached, such as vim+python312; a version or a -variant is not supported", pkg)
	}
	if slices.Contains(portExpressions, strings.ToLower(match[1])) {
		return portSpec{}, fmt.Errorf("invalid MacPorts port %q: MacPorts reads %q as a set of ports, not as one port", pkg, match[1])
	}
	return portSpec{name: match[1], variants: splitVariants(match[2])}, nil
}

// splitVariants reads +b+a as [a b].
func splitVariants(text string) []string {
	variants := strings.FieldsFunc(text, func(r rune) bool { return r == '+' })
	slices.Sort(variants)
	return slices.Compact(variants)
}

func joinVariants(variants []string) string {
	if len(variants) == 0 {
		return ""
	}
	return "+" + strings.Join(variants, "+")
}

func (s portSpec) String() string { return s.name + joinVariants(s.variants) }

// args returns the spec as port reads it: the variants are a word of their own.
func (s portSpec) args() []string {
	if len(s.variants) == 0 {
		return []string{s.name}
	}
	return []string{s.name, joinVariants(s.variants)}
}

// mergeSpecs joins the variants of specs that name the same port. Only one build
// of a port can be active, so that build needs them all.
func mergeSpecs(specs []portSpec) []portSpec {
	var merged []portSpec
	for _, spec := range specs {
		i := slices.IndexFunc(merged, func(other portSpec) bool { return strings.EqualFold(other.name, spec.name) })
		if i < 0 {
			merged = append(merged, spec)
			continue
		}
		merged[i].variants = splitVariants(joinVariants(slices.Concat(merged[i].variants, spec.variants)))
	}
	return merged
}

// installedPort is one build in MacPorts' registry. A port can have several,
// of which at most one is active: only its files are in place.
type installedPort struct {
	name     string
	version  string // such as 9.1.0_0
	variants []string
	active   bool
}

// args names exactly this build. Without a version, port uninstall ignores the
// variants and takes whatever build there is.
func (i installedPort) args() []string {
	return []string{i.name, "@" + i.version + joinVariants(i.variants)}
}

func (i installedPort) equal(other installedPort) bool {
	return slices.Equal(i.args(), other.args())
}

// matches reports whether the build is the port with at least the variants of
// spec. A port's default variants are on without being asked for, so more of
// them is not a difference.
func (s portSpec) matches(port installedPort) bool {
	if !strings.EqualFold(s.name, port.name) {
		return false
	}
	return !slices.ContainsFunc(s.variants, func(variant string) bool { return !slices.Contains(port.variants, variant) })
}

// activePort returns the active build that matches spec. Status, install,
// upgrade and uninstall all decide with it whether spec is installed.
func activePort(ports []installedPort, spec portSpec) (installedPort, bool) {
	i := slices.IndexFunc(ports, func(port installedPort) bool { return port.active && spec.matches(port) })
	if i < 0 {
		return installedPort{}, false
	}
	return ports[i], true
}

// installedLine matches a line of port installed, such as
// "  vim @9.1.0_0+huge+python312 (active)".
var installedLine = regexp.MustCompile(`^\s+(\S+) @(\S*?_\d+)((?:\+[A-Za-z_][A-Za-z0-9_.]*)*)( \(active\))?\s*$`)

// queryPorts returns every installed build of the ports that specs name. It
// needs no administrator rights, and it exits 0 when none of them is installed.
func queryPorts(ctx context.Context, port string, specs []portSpec) ([]installedPort, error) {
	args := []string{"-q", "installed"}
	for _, spec := range specs {
		if !slices.Contains(args[2:], spec.name) {
			args = append(args, spec.name)
		}
	}
	output, _, err := sdk.RunQuery(ctx, port, args...)
	if err != nil {
		return nil, err
	}
	var ports []installedPort
	for line := range strings.Lines(output) {
		match := installedLine.FindStringSubmatch(line)
		if match == nil {
			if strings.Contains(line, " @") {
				return nil, fmt.Errorf("cannot read the installed port in MacPorts' answer %q", strings.TrimSpace(line))
			}
			continue
		}
		ports = append(ports, installedPort{name: match[1], version: match[2], variants: splitVariants(match[3]), active: match[4] != ""})
	}
	return ports, nil
}

// checkVariants fails when a port does not have a variant that specs ask for.
// port install only ignores such a variant, and then may replace the active
// build with one that lacks other variants.
func checkVariants(ctx context.Context, port string, specs []portSpec) error {
	args := []string{"-q", "info", "--line", "--name", "--variants"}
	options := len(args)
	for _, spec := range specs {
		if len(spec.variants) > 0 {
			args = append(args, spec.name)
		}
	}
	if len(args) == options {
		return nil
	}
	output, _, err := sdk.RunQuery(ctx, port, args...)
	if err != nil {
		return err
	}
	// Each line has a name, a tab, and the variants with commas between them.
	for line := range strings.Lines(output) {
		name, list, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !ok {
			continue
		}
		variants := strings.Split(list, ",")
		for _, spec := range specs {
			if !strings.EqualFold(spec.name, name) {
				continue
			}
			for _, variant := range spec.variants {
				if !slices.Contains(variants, variant) {
					return fmt.Errorf("%s has no variant %s; its variants are: %s", name, variant, cmp.Or(strings.Join(variants, ", "), "none"))
				}
			}
		}
	}
	return nil
}
