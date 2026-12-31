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

// ValidateApplicationGraph checks the effective application set as a whole:
// providers must be known and compatible with the option's platforms, and
// dependencies that name DevEx applications must not form cycles. Dependencies
// that match no application are native packages and are not reported.
//
// File in each error is the application name.
func ValidateApplicationGraph(apps []types.CrossPlatformApp) []ValidationError {
	return validateApplicationGraph(apps, nil)
}

// validateApplicationGraph is ValidateApplicationGraph where the apps in
// catalogOnly (by normalizeDepName) only resolve names and take part in cycles.
func validateApplicationGraph(apps []types.CrossPlatformApp, catalogOnly map[string]bool) (errs []ValidationError) {
	owners := map[string][]string{} // lower-case name or single package -> app names
	byName := map[string]string{}
	definitions := map[string]types.CrossPlatformApp{}
	for _, app := range apps {
		lower := strings.ToLower(strings.TrimSpace(app.Name))
		byName[lower] = app.Name
		if catalogOnly[normalizeDepName(app.Name)] {
			continue
		}
		owners[lower] = []string{app.Name}
		definitions[app.Name] = app
	}
	// A single package identifier refers to the app when listed in conflicts.
	for _, app := range apps {
		if catalogOnly[normalizeDepName(app.Name)] {
			continue
		}
		for _, opt := range app.Install {
			fields := strings.Fields(opt.InstallCommand())
			if len(fields) != 1 {
				continue
			}
			key := strings.ToLower(fields[0])
			if _, named := byName[key]; !named || catalogOnly[key] {
				owners[key] = append(owners[key], app.Name)
			}
		}
	}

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
		if catalogOnly[normalizeDepName(app.Name)] {
			continue
		}
		for i, file := range app.ConfigFiles {
			checkConfigFile(app.Name, file, fmt.Sprintf("config_files[%d]", i))
		}
		for i, theme := range app.Themes {
			for j, file := range theme.Files {
				checkConfigFile(app.Name, file, fmt.Sprintf("themes[%d].files[%d]", i, j))
			}
		}
		checkSandboxPrerequisites(app.Name, app.SandboxPrerequisites, "")

		for i, conflict := range app.Conflicts {
			for _, target := range owners[strings.ToLower(conflict)] {
				if target == app.Name {
					continue
				}
				if !shareHost(app.Install, definitions[target].Install) {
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
			if method == types.InstallMethodPlugin {
				if _, _, err := types.ParsePluginCommand(opt.InstallCommand()); err != nil {
					errs = append(errs, ValidationError{File: app.Name, Field: field + ".plugin.packages", Message: err.Error()})
				}
				if strings.TrimSpace(opt.UninstallCommand()) != "" {
					if _, _, err := types.ParsePluginCommand(opt.UninstallCommand()); err != nil {
						errs = append(errs, ValidationError{File: app.Name, Field: field + ".plugin.options.uninstall_command", Message: err.Error()})
					}
				}
				if strings.TrimSpace(opt.UpgradeCommand()) != "" {
					if _, _, err := types.ParsePluginCommand(opt.UpgradeCommand()); err != nil {
						errs = append(errs, ValidationError{File: app.Name, Field: field + ".plugin.options.upgrade_command", Message: err.Error()})
					}
				}
			}
			if ClassifyInstallMethod(method) == MethodUnknown {
				if !providers.InstalledSkipped() {
					errs = append(errs, ValidationError{
						File: app.Name, Field: field + ".provider",
						Message: providers.Unknown(method).Error(),
					})
				}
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
		}
	}

	errs = append(errs, findDependencyCycles(apps)...)
	return errs
}

func normalizeDepName(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// findDependencyCycles checks for application dependency cycles per
// representative host using the same alias and option selection as install
// planning. An over-approximated graph prunes apps that cannot lie on any cycle
// before enumerating hosts.
func findDependencyCycles(apps []types.CrossPlatformApp) []ValidationError {
	nameOwner := make(map[string]string, len(apps))
	cmdOwners := make(map[string][]string, len(apps))
	for _, app := range apps {
		if key := normalizeDepName(app.Name); key != "" {
			nameOwner[key] = app.Name
		}
		for _, opt := range app.Install {
			if strings.TrimSpace(opt.Provider) == "" {
				continue
			}
			for _, id := range types.DependencyIdentifiers(opt) {
				if key := normalizeDepName(id); key != "" && !slices.Contains(cmdOwners[key], app.Name) {
					cmdOwners[key] = append(cmdOwners[key], app.Name)
				}
			}
		}
	}

	outAdj := make(map[string][]string, len(apps))
	inAdj := make(map[string][]string, len(apps))
	appDepKeys := make(map[string][]string, len(apps))
	for _, app := range apps {
		var depKeys []string
		for _, opt := range app.Install {
			if strings.TrimSpace(opt.Provider) == "" {
				continue
			}
			resolved := app.ResolvedOption(opt)
			for _, dep := range resolved.DependsOn {
				key := normalizeDepName(dep)
				if key == "" {
					continue
				}
				if !slices.Contains(depKeys, key) {
					depKeys = append(depKeys, key)
				}
				if target, ok := nameOwner[key]; ok {
					if target != app.Name && !slices.Contains(outAdj[app.Name], target) {
						outAdj[app.Name] = append(outAdj[app.Name], target)
						inAdj[target] = append(inAdj[target], app.Name)
					}
					continue
				}
				for _, target := range cmdOwners[key] {
					if target != app.Name && !slices.Contains(outAdj[app.Name], target) {
						outAdj[app.Name] = append(outAdj[app.Name], target)
						inAdj[target] = append(inAdj[target], app.Name)
					}
				}
			}
		}
		if len(depKeys) > 0 {
			appDepKeys[app.Name] = depKeys
		}
	}

	remaining := pruneAcyclicNodes(apps, outAdj, inAdj)
	if len(remaining) == 0 {
		return nil
	}

	// Keep catalog order over remaining apps plus any app their dependency
	// names can refer to, since catalog order decides alias ties.
	relevantSet := make(map[string]bool, len(remaining))
	for name := range remaining {
		relevantSet[name] = true
		for _, key := range appDepKeys[name] {
			if target, ok := nameOwner[key]; ok {
				relevantSet[target] = true
			} else {
				for _, owner := range cmdOwners[key] {
					relevantSet[owner] = true
				}
			}
		}
	}

	remainingApps := make([]types.CrossPlatformApp, 0, len(remaining))
	relevantApps := make([]types.CrossPlatformApp, 0, len(relevantSet))
	var relevantOpts []types.InstallOption
	for _, app := range apps {
		if relevantSet[app.Name] {
			relevantApps = append(relevantApps, app)
			relevantOpts = append(relevantOpts, app.Install...)
		}
		if remaining[app.Name] {
			remainingApps = append(remainingApps, app)
		}
	}

	seenCycles := map[string]bool{}
	var errs []ValidationError
	for _, host := range representativeHosts(relevantOpts) {
		aliases := types.DependencyAliasesForHost(relevantApps, host.goos, host.detected)
		graph := make(map[string][]string, len(remainingApps))
		for _, app := range remainingApps {
			for _, opt := range app.SelectableOptionsForHost(host.goos, host.detected) {
				for _, dep := range opt.DependsOn {
					target, ok := aliases[normalizeDepName(dep)]
					if !ok || target == app.Name {
						continue
					}
					if !slices.Contains(graph[app.Name], target) {
						graph[app.Name] = append(graph[app.Name], target)
					}
				}
			}
		}
		for _, cycle := range findCycles(graph) {
			key := canonicalCycle(cycle)
			if seenCycles[key] {
				continue
			}
			seenCycles[key] = true
			errs = append(errs, ValidationError{
				File:    cycle[0],
				Field:   host.goos + ".depends_on",
				Message: "dependency cycle: " + strings.Join(cycle, " -> ") + "; remove a dependency edge or choose a definition without this cycle",
			})
		}
	}
	return errs
}

func pruneAcyclicNodes(apps []types.CrossPlatformApp, outAdj, inAdj map[string][]string) map[string]bool {
	outDeg := make(map[string]int, len(apps))
	inDeg := make(map[string]int, len(apps))
	removed := make(map[string]bool, len(apps))
	var queue []string
	for _, app := range apps {
		outDeg[app.Name] = len(outAdj[app.Name])
		inDeg[app.Name] = len(inAdj[app.Name])
		if outDeg[app.Name] == 0 || inDeg[app.Name] == 0 {
			removed[app.Name] = true
			queue = append(queue, app.Name)
		}
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, v := range outAdj[u] {
			if removed[v] {
				continue
			}
			inDeg[v]--
			if inDeg[v] == 0 {
				removed[v] = true
				queue = append(queue, v)
			}
		}
		for _, w := range inAdj[u] {
			if removed[w] {
				continue
			}
			outDeg[w]--
			if outDeg[w] == 0 {
				removed[w] = true
				queue = append(queue, w)
			}
		}
	}
	remaining := make(map[string]bool)
	for _, app := range apps {
		if !removed[app.Name] {
			remaining[app.Name] = true
		}
	}
	return remaining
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
