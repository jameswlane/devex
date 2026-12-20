package types

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// PackageInstallRequest separates identifiers from native manager options. It is
// serialized to the existing plugin argv protocol, never to a shell program.
type PackageInstallRequest struct {
	Packages []string
	Options  []string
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
	if len(packages) == 0 {
		var err error
		tokens, err = splitPackageCommand(command)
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
		tokens = tokens[start:]
		if policy.DefaultRemote != "" && verb == "install" && len(tokens) > 1 && tokens[0] == policy.DefaultRemote {
			tokens = tokens[1:]
		}
		if len(options) > 0 {
			parsed, err := ResolvePackageInstall(method, "", []string{"validation"}, options)
			if err != nil {
				return request, err
			}
			tokens = append(append([]string{}, tokens...), parsed.Options...)
		}
	}
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if !strings.HasPrefix(token, "-") {
			if len(packages) > 0 {
				return request, fmt.Errorf("option value %q has no option", token)
			}
			request.Packages = append(request.Packages, token)
			continue
		}
		name, value, inline := strings.Cut(token, "=")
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
	for _, pkg := range request.Packages {
		if pkg == "" || strings.HasPrefix(pkg, "-") || strings.ContainsAny(pkg, "\x00\n\r;&|<>`$") {
			return request, fmt.Errorf("invalid package identifier %q", pkg)
		}
	}
	return request, nil
}

// splitPackageCommand handles quotes and escapes without expansion or execution.
// Shell operators outside quotes belong in explicit installation hooks.
func splitPackageCommand(command string) ([]string, error) {
	tokens := []string{}
	var token strings.Builder
	var quote rune
	escaped, started := false, false
	for index, c := range command {
		if c == 0 || c == '\n' || c == '\r' {
			return nil, fmt.Errorf("move shell commands to pre_install or post_install")
		}
		if escaped {
			token.WriteRune(c)
			escaped = false
			started = true
			continue
		}
		if c == '\\' && quote == '"' && index+1 < len(command) && !strings.ContainsRune("\\\"$`", rune(command[index+1])) {
			token.WriteRune(c)
			started = true
			continue
		}
		if c == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				token.WriteRune(c)
			}
			started = true
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			started = true
			continue
		}
		if strings.ContainsRune("|;&`", c) || c == '$' {
			return nil, fmt.Errorf("move shell commands to pre_install or post_install")
		}
		if unicode.IsSpace(c) {
			if started {
				tokens = append(tokens, token.String())
				token.Reset()
				started = false
			}
			continue
		}
		token.WriteRune(c)
		started = true
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("unterminated quote or escape in install_command")
	}
	if started {
		tokens = append(tokens, token.String())
	}
	return tokens, nil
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
		return a.UninstallCommand
	}
	if len(a.Packages) == 0 {
		return a.WithKindSelector(a.InstallCommand)
	}
	args := append([]string{}, a.Packages...)
	if kindOption(providers.Policy(a.InstallMethod)) != "" {
		// Keep zypper's package or pattern selection, which names what to
		// query, and winget's scope, which checks at the scope that installed.
		if request, err := ResolvePackageInstall(a.InstallMethod, "", a.Packages, a.Options); err == nil {
			if selector := kindSelector(a.InstallMethod, request.Options); selector != "" {
				args = append([]string{selector}, args...)
			}
		}
	}
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
	}
	return a.InstallMethod + " install " + strings.Join(args, " ")
}

// WithKindSelector appends the app's typed kind selection to a legacy command
// string that does not select a kind itself, so query and removal act on the
// same kind that installation chose: Zypper's --type or winget's --scope.
func (a AppConfig) WithKindSelector(command string) string {
	if kindOption(providers.Policy(a.InstallMethod)) == "" || strings.TrimSpace(command) == "" {
		return command
	}
	tokens, err := splitPackageCommand(command)
	if err != nil || kindSelector(a.InstallMethod, tokens) != "" {
		return command
	}
	selector := kindSelector(a.InstallMethod, a.Options)
	if selector == "" && command != a.InstallCommand {
		// A selector written only in install_command still applies to removal.
		if installTokens, err := splitPackageCommand(a.InstallCommand); err == nil {
			selector = kindSelector(a.InstallMethod, installTokens)
		}
	}
	if selector == "" {
		return command
	}
	return command + " " + selector
}

// A query target such as a container name never overrides an explicit
// uninstall operand. Only a kind or installation scope carries over.
func kindOption(policy providers.CatalogDeclaration) string {
	if policy.ScopeOption != "" {
		return policy.ScopeOption
	}
	return policy.Selector
}

// kindSelector returns the last kind selection in tokens, normalized to one
// token, or "" when there is none.
func kindSelector(method string, tokens []string) string {
	policy := providers.Policy(method)
	kind := kindOption(policy)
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
