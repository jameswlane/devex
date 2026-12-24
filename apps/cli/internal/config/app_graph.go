package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// builtinMethods are install methods the CLI runs itself rather than through
// a provider plugin: "plugin" runs a named plugin's own command, and that
// plugin decides where it works; "script" runs the option's shell command.
var builtinMethods = []string{types.InstallMethodPlugin, "script"}

// IsBuiltinInstallMethod reports whether the CLI runs this method directly.
func IsBuiltinInstallMethod(method string) bool {
	return slices.Contains(builtinMethods, method)
}

// InstallMethodSupport classifies an install method.
type InstallMethodSupport int

const (
	// MethodUnknown names no provider a plugin manifest declares: the
	// definition is malformed.
	MethodUnknown InstallMethodSupport = iota
	// MethodSupported is a built-in method or a provider a plugin declares.
	MethodSupported
)

// ClassifyInstallMethod reports whether DevEx can install with a method.
// Providers come from plugin manifests (the cached registry index and the
// installed plugins); see package providers. While no manifest declares any
// provider every method is accepted, since none can be checked.
func ClassifyInstallMethod(method string) InstallMethodSupport {
	if IsBuiltinInstallMethod(method) || !providers.Known() {
		return MethodSupported
	}
	if _, ok := providers.Lookup(method); ok {
		return MethodSupported
	}
	return MethodUnknown
}

// SupportedInstallMethods lists the built-in methods and the providers plugin
// manifests declare. A non-empty platform (linux, macos, windows) limits the
// list to methods supported there; all_platforms limits it to methods
// supported on all three; "" returns every method.
func SupportedInstallMethods(platform string) []string {
	var methods []string
	for _, method := range append(append([]string(nil), builtinMethods...), providers.Names()...) {
		if InstallMethodSupportsPlatform(method, platform) && !slices.Contains(methods, method) {
			methods = append(methods, method)
		}
	}
	sort.Strings(methods)
	return methods
}

// InstallMethodSupportsPlatform reports whether a method can install on a
// platform key. all_platforms requires support for linux, macos and windows;
// "" accepts any known method. Unknown methods return false; callers classify
// the method separately. While no manifest declares any provider every
// method is accepted.
func InstallMethodSupportsPlatform(method, platform string) bool {
	if IsBuiltinInstallMethod(method) || !providers.Known() {
		return true
	}
	provider, ok := providers.Lookup(method)
	if !ok {
		return false
	}
	if len(provider.Platforms) == 0 {
		// An installed plugin whose registry entry is not cached reports no
		// platforms (--plugin-info has none); it runs here, so do not
		// restrict it.
		return true
	}
	switch platform {
	case "":
		return true
	case "all_platforms":
		return provider.Supports(providers.Linux) &&
			provider.Supports(providers.MacOS) &&
			provider.Supports(providers.Windows)
	default:
		return provider.Supports(platform)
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
	owners := map[string][]string{} // lower-case name or single package -> app names
	byName := map[string]string{}
	definitions := map[string]types.CrossPlatformApp{}
	for _, app := range apps {
		lower := strings.ToLower(strings.TrimSpace(app.Name))
		owners[lower] = []string{app.Name}
		byName[lower] = app.Name
		definitions[app.Name] = app
	}
	// A single package identifier refers to the app when listed in conflicts.
	for _, app := range apps {
		for _, opt := range app.Install {
			fields := strings.Fields(opt.InstallCommand())
			if len(fields) != 1 {
				continue
			}
			key := strings.ToLower(fields[0])
			if _, named := byName[key]; !named {
				owners[key] = append(owners[key], app.Name)
			}
		}
	}

	// depends_on names resolve per OS family, as install planning does.
	aliases := map[string]map[string]string{}
	for _, osFamily := range []string{"linux", "macos", "windows"} {
		aliases[osFamily] = types.DependencyAliasesForOS(apps, osFamily)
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
			for _, target := range owners[strings.ToLower(conflict)] {
				if target == app.Name {
					continue
				}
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
				break
			}
		}

		for i, opt := range app.Install {
			field := fmt.Sprintf("install[%d]", i)
			method := opt.Provider
			if ClassifyInstallMethod(method) == MethodUnknown {
				errs = append(errs, ValidationError{
					File: app.Name, Field: field + ".provider",
					Message: providers.Unknown(method).Error(),
				})
			} else if len(opt.Platforms) > 0 {
				for _, osFamily := range optionOSFamilies(opt) {
					if (osFamily == "linux" || osFamily == "macos" || osFamily == "windows") && !InstallMethodSupportsPlatform(method, osFamily) {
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
				for _, dependency := range resolved.DependsOn {
					target, ok := aliases[osFamily][strings.ToLower(strings.TrimSpace(dependency))]
					if !ok || target == app.Name {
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
