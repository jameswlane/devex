package types

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// versionRelation matches a package name followed by < or > and a version, such
// as git>=2.40 or "git >= 2.40". Only the native system package managers take
// these; elsewhere < and > stay invalid, because on Windows npm and pnpm run
// through cmd.exe, which would redirect to a file.
var versionRelation = regexp.MustCompile(`^([^<>=\s]+)\s*[<>]=?\s*[A-Za-z0-9][A-Za-z0-9._:+~^-]*$`)

// PackageInstallRequest separates identifiers from native manager options. It is
// serialized to the existing plugin argv protocol, never to a shell program.
type PackageInstallRequest struct {
	Packages []string
	Options  []string
	// Command holds the words after the image in `docker run IMAGE COMMAND...`.
	// They run inside the container and name nothing to install.
	Command []string
}

// ResolvePackageInstall prefers structured fields and otherwise adapts legacy
// install_command strings. Mixing representations is rejected to avoid ambiguity.
func ResolvePackageInstall(method, command string, packages, options []string) (PackageInstallRequest, error) {
	request := PackageInstallRequest{Packages: append([]string{}, packages...)}
	if method == InstallMethodPlugin && (len(packages) > 0 || len(options) > 0) {
		return request, fmt.Errorf("plugin steps take their arguments in install_command, such as \"package-manager-docker ensure-installed --add-user\", not in packages or options")
	}
	if len(packages) > 0 && command != "" {
		return request, fmt.Errorf("use packages or install_command, not both")
	}
	policy := providers.Policy(method)
	tokens := options
	// runs marks a provider's own verb, such as `docker run`: its first operand
	// is the image, and everything after it is the container's command.
	runs := false
	var extraOptions []string
	if len(packages) == 0 {
		var err error
		tokens, err = SplitInstallCommand(method, command)
		if err != nil {
			return request, err
		}
		start := 0
		if len(tokens) > 1 && tokens[0] == "sudo" {
			start++
		}
		if start < len(tokens)-1 && (tokens[start] == method || slices.Contains(policy.Aliases, tokens[start])) {
			start++
		}
		if start < len(tokens)-1 && isPackageManager(tokens[start]) && tokens[start] != method && !slices.Contains(policy.Aliases, tokens[start]) {
			if !policy.Known {
				return request, providers.MissingPolicyError(method)
			}
			return request, fmt.Errorf("unexpected manager executable %q for %s", tokens[start], method)
		}
		// A consumed executable must introduce a recognized operation. Setup's
		// database containers spell Docker's as `docker run`.
		isVerb := func(token string) bool {
			return token == "install" || token == "remove" || token == "uninstall" || (policy.Verb != "" && token == policy.Verb)
		}
		if start > 0 {
			if start >= len(tokens) || !isVerb(tokens[start]) {
				if !policy.Known {
					return request, providers.MissingPolicyError(method)
				}
				return request, fmt.Errorf("manager executable requires install, remove or uninstall")
			}
		}
		verb := ""
		if start < len(tokens) && (start > 0 || len(tokens) > 1) && isVerb(tokens[start]) {
			verb = tokens[start]
			start++
		}
		runs = policy.Verb != "" && verb == policy.Verb
		tokens = tokens[start:]
		if policy.DefaultRemote != "" && verb == "install" && len(tokens) > 1 && tokens[0] == policy.DefaultRemote {
			tokens = tokens[1:]
		}
		if len(options) > 0 {
			parsed, err := ResolvePackageInstall(method, "", []string{"validation"}, options)
			if err != nil {
				return request, err
			}
			extraOptions = parsed.Options
		}
	}
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if !strings.HasPrefix(token, "-") {
			if len(packages) > 0 {
				return request, fmt.Errorf("option value %q has no option", token)
			}
			request.Packages = append(request.Packages, token)
			if runs {
				request.Command = append(request.Command, tokens[i+1:]...)
				break
			}
			continue
		}
		name, value, inline := strings.Cut(token, "=")
		if method == "winget" && strings.EqualFold(name, "--source") {
			name = "--source"
		}
		if long := policy.Short[name]; long != "" {
			name = long
		}
		takesValue := slices.Contains(policy.Values, name)
		ok := takesValue || slices.Contains(policy.Flags, name) || name == "-y" || name == "--yes" || (method == InstallMethodPlugin && pluginFlagPattern.MatchString(name))
		if !ok {
			if !policy.Known {
				// Options are the provider's to define; without its policy
				// they cannot be checked here, only refused.
				return request, providers.MissingPolicyError(method)
			}
			return request, fmt.Errorf("unsupported %s package option %q", method, name)
		}
		if takesValue {
			if !inline {
				i++
				if i >= len(tokens) || strings.HasPrefix(tokens[i], "-") {
					return request, fmt.Errorf("option %s requires a value", name)
				}
				value = tokens[i]
			}
			if value == "" || strings.ContainsAny(value, "\x00\n\r") {
				return request, fmt.Errorf("option %s requires a nonempty single-line value", name)
			}
			if allowed := policy.Choices[name]; len(allowed) > 0 && !slices.Contains(allowed, value) {
				return request, fmt.Errorf("%s option %s must be %s, not %q", method, name, strings.Join(allowed, " or "), value)
			}
			request.Options = append(request.Options, name+"="+value)
		} else {
			if inline {
				return request, fmt.Errorf("option %s does not accept a value", name)
			}
			// Released plugins already choose their own confirmation policy.
			if name != "-y" && name != "--yes" {
				request.Options = append(request.Options, name)
			}
		}
	}
	request.Options = append(request.Options, extraOptions...)
	for _, pkg := range request.Packages {
		name := pkg
		if m := versionRelation.FindStringSubmatch(pkg); m != nil {
			if !policy.Known {
				return request, providers.MissingPolicyError(method)
			}
			if providers.HasRole(method, "system-packages") {
				name = m[1]
			}
		}
		if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\n\r;&|<>`$") {
			return request, fmt.Errorf("invalid package identifier %q", pkg)
		}
	}
	return request, nil
}

// ErrShellSyntax reports an install command that only a shell can run.
var ErrShellSyntax = errors.New("shell syntax")

// SplitInstallCommand returns the words before provider-specific verbs and
// flags are consumed. A script that needs shell evaluation stays intact.
func SplitInstallCommand(method, command string) ([]string, error) {
	if method == "script" {
		split, err := SplitCommand(command)
		if err != nil {
			return nil, err
		}
		if split.NeedsShell {
			return []string{command}, nil
		}
		return split.Words, nil
	}
	if providers.Policy(method).Verb != "" {
		return splitDirectCommand(command)
	}
	return splitPackageCommand(command)
}

// packageListRune matches a character that is special to a shell but plain text
// in a package list, such as git>=2.40 or uvicorn[standard]. After a $ it can
// start an expansion instead.
var packageListRune = regexp.MustCompile(`\$?[<>*?\[\]{}()~#!]`)

// splitPackageCommand splits a list of packages and options, or a package
// manager command, with a shell's quotes and escapes. Shell operators and
// expansions belong in explicit installation hooks.
func splitPackageCommand(command string) ([]string, error) {
	// Private-use characters that the list doesn't have stand for them meanwhile.
	base := '\uE000'
	masks := func(r rune) bool { return r > base && r <= base+unicode.MaxASCII }
	for strings.ContainsFunc(command, masks) {
		base += unicode.MaxASCII
	}
	masked := packageListRune.ReplaceAllStringFunc(command, func(match string) string {
		if len(match) > 1 {
			return match
		}
		return string(base + rune(match[0]))
	})
	// A list has no command, so its first word must not read as a keyword or an
	// assignment.
	words, err := splitDirectCommand("list " + masked)
	if err != nil {
		return nil, err
	}
	words = words[1:]
	for i, word := range words {
		words[i] = strings.Map(func(r rune) rune {
			if masks(r) {
				return r - base
			}
			return r
		}, word)
	}
	return words, nil
}

// splitDirectCommand returns the words of a command that runs without a shell.
func splitDirectCommand(command string) ([]string, error) {
	split, err := SplitCommand(command)
	if err != nil {
		return nil, err
	}
	if split.NeedsShell {
		return nil, fmt.Errorf("%w (%s) is not allowed here; quote the word to pass it as written, or move shell commands to pre_install or post_install", ErrShellSyntax, split.ShellReason)
	}
	return split.Words, nil
}

// ReadPackageInstall resolves what a command installed, for status, removal and
// container lookups. They don't run it, so a command that only bash can run,
// such as docker run -v ~/data:/data app:1, or a docker run command with
// options DevEx does not execute directly (such as --rm or -it), still names
// its image and known options.
func ReadPackageInstall(method, command string, packages, options []string) (PackageInstallRequest, error) {
	request, err := ResolvePackageInstall(method, command, packages, options)
	if err == nil {
		return request, nil
	}
	policy := providers.Policy(method)
	if method == "docker" && len(packages) == 0 && policy.Known {
		if parsed, ok, parseErr := readDockerRunInstall(policy, command, options); ok {
			return parsed, parseErr
		}
	}
	if !errors.Is(err, ErrShellSyntax) || policy.Verb == "" {
		return request, err
	}
	split, splitErr := SplitCommand(command)
	if splitErr != nil || len(split.SourceWords) == 0 {
		return request, err
	}
	return ResolvePackageInstall(method, JoinCommandWords(split.SourceWords), packages, options)
}

func readDockerRunInstall(policy providers.CatalogDeclaration, command string, extraOptions []string) (PackageInstallRequest, bool, error) {
	split, err := SplitCommand(command)
	if err != nil {
		return PackageInstallRequest{}, true, err
	}
	words := split.SourceWords
	start := 0
	if len(words) > 1 && words[0] == "sudo" {
		start++
	}
	if start >= len(words) || (words[start] != "docker" && !slices.Contains(policy.Aliases, words[start])) {
		return PackageInstallRequest{}, false, nil
	}
	start++
	if start >= len(words) || words[start] != policy.Verb {
		return PackageInstallRequest{}, false, nil
	}
	start++

	parsed := parseDockerRunWords(words[start:])
	var request PackageInstallRequest
	for _, opt := range parsed.options {
		name := opt.name
		if long := policy.Short[name]; long != "" {
			name = long
		}
		if slices.Contains(policy.Values, name) {
			if !opt.hasValue {
				return request, true, fmt.Errorf("option %s requires a value", name)
			}
			if opt.value == "" || strings.ContainsAny(opt.value, "\x00\n\r") {
				return request, true, fmt.Errorf("option %s requires a nonempty single-line value", name)
			}
			if allowed := policy.Choices[name]; len(allowed) > 0 && !slices.Contains(allowed, opt.value) {
				return request, true, fmt.Errorf("docker option %s must be %s, not %q", name, strings.Join(allowed, " or "), opt.value)
			}
			request.Options = append(request.Options, name+"="+opt.value)
			continue
		}
		if slices.Contains(policy.Flags, name) {
			if !opt.hasValue || strings.EqualFold(opt.value, "true") {
				request.Options = append(request.Options, name)
			}
		}
	}
	if len(extraOptions) > 0 {
		resolvedExtra, err := ResolvePackageInstall("docker", "", []string{"validation"}, extraOptions)
		if err != nil {
			return request, true, err
		}
		request.Options = append(request.Options, resolvedExtra.Options...)
	}
	if parsed.image == "" {
		return request, true, errors.New("the docker run command names no image")
	}
	if strings.HasPrefix(parsed.image, "-") || strings.ContainsAny(parsed.image, "\x00\n\r;&|<>`$") {
		return request, true, fmt.Errorf("invalid package identifier %q", parsed.image)
	}
	request.Packages = []string{parsed.image}
	request.Command = parsed.command
	return request, true, nil
}

// CheckInstallCommandSyntax checks command syntax and plugin request options
// before an install runs its hooks.
func CheckInstallCommandSyntax(method, command string) error {
	if method == InstallMethodPlugin {
		_, args, err := ParsePluginCommand(command)
		if err != nil {
			return err
		}
		_, err = sdk.RequestFromArgs(args[0], args[1:])
		return err
	}
	if method != "script" && providers.Policy(method).Verb == "" {
		return nil
	}
	_, err := SplitCommand(command)
	return err
}

// ScriptDownloadPackages extracts package identifiers from a script-download
// command, dropping flags and any leading sudo, provider name and verb. A
// provider name without a verb after it is a package.
func ScriptDownloadPackages(method, command string) []string {
	tokens, err := splitPackageCommand(command)
	if err != nil {
		tokens = strings.Fields(command)
	}
	tokens = slices.DeleteFunc(tokens, func(token string) bool { return strings.HasPrefix(token, "-") })
	isVerb := func(token string) bool {
		return token == "install" || token == "remove" || token == "uninstall"
	}
	if len(tokens) > 1 && tokens[0] == "sudo" {
		tokens = tokens[1:]
	}
	if len(tokens) > 1 && (tokens[0] == method || slices.Contains(providers.Policy(method).Aliases, tokens[0])) && isVerb(tokens[1]) {
		tokens = tokens[1:]
	}
	if len(tokens) > 1 && isVerb(tokens[0]) {
		tokens = tokens[1:]
	}
	return tokens
}

func isPackageManager(name string) bool {
	if name == "sudo" {
		return true
	}
	if _, ok := providers.Lookup(name); ok {
		return true
	}
	for _, provider := range providers.Names() {
		if slices.Contains(providers.Policy(provider).Aliases, name) {
			return true
		}
	}
	return false
}

// PackageQueryCommand adapts structured identifiers for the existing read/remove
// interface. Installation options are never applied to a read operation.
func (a AppConfig) PackageQueryCommand() string {
	if providers.Policy(a.InstallMethod).QueryUninstall && strings.TrimSpace(a.UninstallCommand) != "" {
		// rpm installs a file but queries a package name; uninstall_command
		// names the package even after the installed file is gone.
		return a.WithKindSelector(a.UninstallCommand)
	}
	if len(a.Packages) == 0 {
		return a.WithKindSelector(a.InstallCommand)
	}
	args := append([]string{}, a.Packages...)
	policy := providers.Policy(a.InstallMethod)
	if len(kindOptions(policy)) > 0 || policy.TargetOption != "" {
		// Keep zypper's package or pattern selection, which names what to
		// query, winget's scope, which checks at the scope that installed, and
		// docker's --name, which names the container.
		if request, err := ResolvePackageInstall(a.InstallMethod, "", a.Packages, a.Options); err == nil {
			selectors := kindSelectors(a.InstallMethod, request.Options)
			if target := kindSelector(policy, policy.TargetOption, request.Options); target != "" {
				selectors = append(selectors, target)
			}
			args = append(selectors, args...)
		}
	}
	for i, arg := range args {
		args[i] = quotePackageArg(arg)
	}
	return a.InstallMethod + " install " + strings.Join(args, " ")
}

func quotePackageArg(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}

// WithKindSelector carries the app's typed kind selection into a legacy command
// string that does not select a kind itself, so query and removal act on the
// same kind that installation chose: Zypper's --type or winget's --scope.
// For a single bare identifier, it emits an explicit manager command with the
// selectors before the package so appending a second token cannot make
// ResolvePackageInstall misread a package named after the manager, an alias,
// sudo, or an operation verb.
func (a AppConfig) WithKindSelector(command string) string {
	policy := providers.Policy(a.InstallMethod)
	if len(kindOptions(policy)) == 0 || strings.TrimSpace(command) == "" {
		return command
	}
	tokens, err := splitPackageCommand(command)
	if err != nil {
		return command
	}
	var installTokens []string
	if command != a.InstallCommand {
		// A selector written only in install_command still applies to removal.
		installTokens, _ = splitPackageCommand(a.InstallCommand)
	}
	var carried []string
	for _, kind := range kindOptions(policy) {
		if kindSelector(policy, kind, tokens) != "" {
			continue
		}
		selector := kindSelector(policy, kind, a.Options)
		if selector == "" {
			selector = kindSelector(policy, kind, installTokens)
		}
		if selector != "" {
			carried = append(carried, quotePackageArg(selector))
		}
	}
	if len(carried) == 0 {
		return command
	}
	if len(tokens) == 1 && !strings.HasPrefix(tokens[0], "-") {
		return a.InstallMethod + " remove " + strings.Join(carried, " ") + " " + strings.TrimSpace(command)
	}
	return command + " " + strings.Join(carried, " ")
}

// A query target such as a container name never overrides an explicit
// uninstall operand. Only a kind or installation scope carries over: a
// provider may declare both, and each carries over on its own.
func kindOptions(policy providers.CatalogDeclaration) []string {
	var kinds []string
	if policy.ScopeOption != "" {
		kinds = append(kinds, policy.ScopeOption)
	}
	if policy.Selector != "" && policy.Selector != policy.ScopeOption {
		kinds = append(kinds, policy.Selector)
	}
	return kinds
}

// kindSelectors returns the last selection of each kind option in tokens,
// normalized to one token each.
func kindSelectors(method string, tokens []string) []string {
	policy := providers.Policy(method)
	var selectors []string
	for _, kind := range kindOptions(policy) {
		if selector := kindSelector(policy, kind, tokens); selector != "" {
			selectors = append(selectors, selector)
		}
	}
	return selectors
}

// kindSelector returns the last selection of one kind option in tokens,
// normalized to one token, or "" when there is none.
func kindSelector(policy providers.CatalogDeclaration, kind string, tokens []string) string {
	selector := ""
	for i, token := range tokens {
		name, value, inline := strings.Cut(token, "=")
		if long := policy.Short[name]; long != "" {
			name = long
		}
		if name == "" || name != kind {
			continue
		}
		if inline {
			selector = name + "=" + value
		} else if i+1 < len(tokens) {
			selector = name + "=" + tokens[i+1]
		}
	}
	return selector
}
