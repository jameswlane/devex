package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// pluginInstallMethods have a package-manager plugin today. Whether that plugin
// is downloaded doesn't matter: offline configurations stay valid.
// Platform capabilities mirror packages/package-manager-*/metadata.yaml;
// "plugin" runs a named plugin's own command, and that plugin decides where
// it works.
var pluginInstallMethods = map[string][]string{
	"apk":      {"linux"},
	"appimage": {"linux"},
	"apt":      {"linux"},
	"brew":     {"macos", "linux"},
	"curlpipe": {"linux", "macos", "windows"},
	"deb":      {"linux"},
	"dnf":      {"linux"},
	"docker":   {"linux", "macos", "windows"},
	"emerge":   {"linux"},
	"eopkg":    {"linux"},
	"flatpak":  {"linux"},
	"mise":     {"linux", "macos", "windows"},
	"nixflake": {"linux", "macos"},
	"nixpkgs":  {"linux", "macos"},
	"pacman":   {"linux"},
	"pip":      {"linux", "macos", "windows"},
	"plugin":   {"linux", "macos", "windows"},
	"rpm":      {"linux"},
	"snap":     {"linux"},
	"winget":   {"windows"},
	"xbps":     {"linux"},
	"yay":      {"linux"},
	"zypper":   {"linux"},
}

// plannedInstallMethods are recognised but have no plugin yet. Entries using
// them are well-formed; they just can't be installed until a plugin exists.
var plannedInstallMethods = map[string]bool{
	"asdf": true, "cargo": true, "chocolatey": true, "dmg": true, "exe": true,
	"go": true, "macports": true, "makepkg": true, "mas": true, "msi": true,
	"npm": true, "pkg": true, "pkg_add": true, "ports": true, "scoop": true,
	"script": true, "yum": true,
}

// InstallMethodSupport classifies an install method.
type InstallMethodSupport int

const (
	// MethodUnknown is a typo or an unsupported method: the definition is malformed.
	MethodUnknown InstallMethodSupport = iota
	// MethodPlanned is recognised but has no plugin yet.
	MethodPlanned
	// MethodSupported has a package-manager plugin.
	MethodSupported
)

// ClassifyInstallMethod reports whether DevEx can install with a method.
func ClassifyInstallMethod(method string) InstallMethodSupport {
	switch {
	case len(pluginInstallMethods[method]) > 0:
		return MethodSupported
	case plannedInstallMethods[method]:
		return MethodPlanned
	default:
		return MethodUnknown
	}
}

// SupportedInstallMethods lists install methods that have a package-manager
// plugin. A non-empty platform (linux, macos, windows) limits the list to
// methods the plugin supports there; all_platforms limits it to methods
// supported on all three; "" returns every method.
func SupportedInstallMethods(platform string) []string {
	var methods []string
	for _, method := range sortedKeys(pluginInstallMethods) {
		if InstallMethodSupportsPlatform(method, platform) {
			methods = append(methods, method)
		}
	}
	return methods
}

// InstallMethodSupportsPlatform reports whether a plugin-backed method can
// install on a platform key. all_platforms requires a plugin for linux, macos
// and windows; "" accepts any plugin-backed method. Unknown methods return
// false; callers classify the method separately.
func InstallMethodSupportsPlatform(method, platform string) bool {
	capabilities := pluginInstallMethods[method]
	if len(capabilities) == 0 {
		return false
	}
	switch platform {
	case "":
		return true
	case "all_platforms":
		return slices.Contains(capabilities, "linux") &&
			slices.Contains(capabilities, "macos") &&
			slices.Contains(capabilities, "windows")
	default:
		return slices.Contains(capabilities, platform)
	}
}

// optionOSFamilies returns the OS families ("linux", "macos", "windows")
// targeted by opt. An option with no platforms targets all three.
func optionOSFamilies(opt types.InstallOption) []string {
	if len(opt.Platforms) == 0 {
		return []string{"linux", "macos", "windows"}
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range opt.Platforms {
		spec, err := types.ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		osFamily := spec.OSFamily()
		if !seen[osFamily] {
			seen[osFamily] = true
			out = append(out, osFamily)
		}
	}
	return out
}

// appOSFamilies returns the set of OS families supported by any install option of app.
func appOSFamilies(app types.CrossPlatformApp) map[string]bool {
	out := map[string]bool{}
	for _, opt := range app.Install {
		if opt.Provider == "" {
			continue
		}
		for _, osFamily := range optionOSFamilies(opt) {
			out[osFamily] = true
		}
	}
	return out
}

// ValidateApplicationGraph checks the effective application set as a whole:
// providers must be known and compatible with the option's platforms, and
// dependencies that name DevEx applications must not form cycles. Dependencies
// that match no application are native packages and are not reported.
//
// File in each error is the application name.
func ValidateApplicationGraph(apps []types.CrossPlatformApp) (errs []ValidationError) {
	index := map[string]string{} // lower-case name or single package -> app name
	byName := map[string]string{}
	definitions := map[string]types.CrossPlatformApp{}
	for _, app := range apps {
		lower := strings.ToLower(strings.TrimSpace(app.Name))
		index[lower] = app.Name
		byName[lower] = app.Name
		definitions[app.Name] = app
	}
	// A single package identifier refers to the app when listed in depends_on.
	for _, app := range apps {
		for _, opt := range app.Install {
			fields := strings.Fields(opt.InstallCommand())
			if len(fields) != 1 {
				continue
			}
			if _, taken := index[strings.ToLower(fields[0])]; !taken {
				index[strings.ToLower(fields[0])] = app.Name
			}
		}
	}

	graphs := map[string]map[string][]string{} // os -> app -> dependency apps
	checkConfigFile := func(appName string, file types.ConfigFile, where string) {
		for i, marker := range file.RequiresAny {
			location := fmt.Sprintf("%s.requires_any[%d]", where, i)
			if strings.TrimSpace(marker) == "" {
				errs = append(errs, ValidationError{File: appName, Field: location, Message: "required marker path must not be empty"})
			}
			for _, part := range strings.FieldsFunc(marker, func(r rune) bool { return r == '/' || r == '\\' }) {
				if part == ".." {
					errs = append(errs, ValidationError{File: appName, Field: location, Message: "required marker path traversal is forbidden"})
				}
			}
		}
	}
	checkSandboxPrerequisites := func(appName string, prereqs []string, where string) {
		for i, prereq := range prereqs {
			location := fmt.Sprintf("%s.sandbox_prerequisites[%d]", where, i)
			if where == "" {
				location = fmt.Sprintf("sandbox_prerequisites[%d]", i)
			}
			trimmed := strings.TrimSpace(prereq)
			if trimmed == "" {
				errs = append(errs, ValidationError{File: appName, Field: location, Message: "sandbox prerequisite name must not be empty"})
				continue
			}
			target, ok := byName[strings.ToLower(trimmed)]
			if !ok {
				errs = append(errs, ValidationError{File: appName, Field: location, Message: fmt.Sprintf("unknown sandbox prerequisite %q: must name an application in the catalog", prereq)})
				continue
			}
			if target == appName {
				errs = append(errs, ValidationError{File: appName, Field: location, Message: fmt.Sprintf("application %q cannot list itself as a sandbox prerequisite", appName)})
			}
		}
	}

	for _, app := range apps {
		for i, file := range app.ConfigFiles {
			checkConfigFile(app.Name, file, fmt.Sprintf("config_files[%d]", i))
		}
		for i, theme := range app.Themes {
			for j, file := range theme.Files {
				checkConfigFile(app.Name, file, fmt.Sprintf("themes[%d].files[%d]", i, j))
			}
		}
		checkSandboxPrerequisites(app.Name, app.SandboxPrerequisites, "")

		appPlatforms := appOSFamilies(app)
		for i, conflict := range app.Conflicts {
			if target, ok := index[strings.ToLower(conflict)]; ok && target != app.Name {
				targetPlatforms := appOSFamilies(definitions[target])
				overlap := false
				for osFamily := range appPlatforms {
					if targetPlatforms[osFamily] {
						overlap = true
						break
					}
				}
				if !overlap {
					continue
				}
				errs = append(errs, ValidationError{
					File:    app.Name,
					Field:   fmt.Sprintf("conflicts[%d]", i),
					Message: fmt.Sprintf("application %q conflicts with %q; remove one application or choose a compatible catalog definition", app.Name, target),
				})
			}
		}

		for i, opt := range app.Install {
			field := fmt.Sprintf("install[%d]", i)
			method := opt.Provider
			if ClassifyInstallMethod(method) == MethodUnknown {
				errs = append(errs, ValidationError{
					File: app.Name, Field: field + ".provider",
					Message: fmt.Sprintf("unknown install method %q; supported methods: %s", method, strings.Join(sortedKeys(pluginInstallMethods), ", ")),
				})
			} else if capabilities := pluginInstallMethods[method]; len(capabilities) > 0 && len(opt.Platforms) > 0 {
				for _, osFamily := range optionOSFamilies(opt) {
					if (osFamily == "linux" || osFamily == "macos" || osFamily == "windows") && !slices.Contains(capabilities, osFamily) {
						errs = append(errs, ValidationError{
							File: app.Name, Field: field + ".provider",
							Message: fmt.Sprintf("install method %q is incompatible with %s", method, osFamily),
						})
					}
				}
			}

			for j, file := range opt.ConfigFiles {
				checkConfigFile(app.Name, file, fmt.Sprintf("%s.config_files[%d]", field, j))
			}
			for j, theme := range opt.Themes {
				for k, file := range theme.Files {
					checkConfigFile(app.Name, file, fmt.Sprintf("%s.themes[%d].files[%d]", field, j, k))
				}
			}
			checkSandboxPrerequisites(app.Name, opt.SandboxPrerequisites, field)

			resolved := app.ResolvedOption(opt)
			for _, osFamily := range optionOSFamilies(opt) {
				if osFamily != "linux" && osFamily != "macos" && osFamily != "windows" {
					continue
				}
				for _, dependency := range resolved.DependsOn {
					target, ok := index[strings.ToLower(dependency)]
					if ok && target == app.Name {
						ok = false
					}
					if !ok {
						continue
					}
					if graphs[osFamily] == nil {
						graphs[osFamily] = map[string][]string{}
					}
					if !slices.Contains(graphs[osFamily][app.Name], target) {
						graphs[osFamily][app.Name] = append(graphs[osFamily][app.Name], target)
					}
				}
			}
		}
	}

	seenCycles := map[string]bool{}
	for _, osFamily := range sortedKeys(graphs) {
		for _, cycle := range findCycles(graphs[osFamily]) {
			key := canonicalCycle(cycle)
			if seenCycles[key] {
				continue
			}
			seenCycles[key] = true
			errs = append(errs, ValidationError{
				File: cycle[0], Field: osFamily + ".depends_on",
				Message: "dependency cycle: " + strings.Join(cycle, " -> ") + "; remove a dependency edge or choose a definition without this cycle",
			})
		}
	}
	return errs
}

// findCycles returns each distinct dependency cycle once, as a path that
// starts and ends at the same application.
func findCycles(graph map[string][]string) [][]string {
	const (
		unvisited = iota
		active
		done
	)
	state := map[string]int{}
	var stack []string
	var cycles [][]string
	seen := map[string]bool{}

	var visit func(string)
	visit = func(node string) {
		state[node] = active
		stack = append(stack, node)
		for _, next := range graph[node] {
			switch state[next] {
			case unvisited:
				visit(next)
			case active:
				start := 0
				for i, name := range stack {
					if name == next {
						start = i
						break
					}
				}
				cycle := append(append([]string{}, stack[start:]...), next)
				key := canonicalCycle(cycle)
				if !seen[key] {
					seen[key] = true
					cycles = append(cycles, cycle)
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[node] = done
	}
	for _, node := range sortedKeys(graph) {
		if state[node] == unvisited {
			visit(node)
		}
	}
	return cycles
}

// canonicalCycle identifies a cycle independent of where it was entered.
func canonicalCycle(cycle []string) string {
	nodes := append([]string{}, cycle[:len(cycle)-1]...)
	sort.Strings(nodes)
	return strings.Join(nodes, "\x00")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
