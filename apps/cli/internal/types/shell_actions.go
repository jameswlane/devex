package types

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// Match redirection targets, including quoted HOME and tilde paths.
var rawRCAppend = regexp.MustCompile(`>>\s*["']?(?:~|\$HOME|\$\{HOME\})["']?/(?:\.bashrc|\.zshrc|\.profile|\.bash_profile|(?:\.config/)?fish/config\.fish|config\.fish)(?:["'\s;]|$)`)

// Protected user configuration must use declarative actions. Reject even reads in
// raw hooks: shell text cannot establish whether an indirect command writes it.
var protectedUserConfig = regexp.MustCompile(`(?i)(?:~|\$HOME|\$\{HOME\}|\$env:USERPROFILE|%USERPROFILE%)["']?[/\\]\.(?:config|[a-z0-9_-]+rc|profile|bash_profile|gitconfig|git-credentials|ssh)(?:[/\\"'\s;]|$)|(?:/home/[^/\s]+|/Users/[^/\s]+|/root)/\.(?:config|[a-z0-9_-]+rc|profile|bash_profile|gitconfig|ssh)(?:[/"'\s;]|$)|\$(?:XDG_CONFIG_HOME|\{XDG_CONFIG_HOME\})`)

// ErrProtectedCopy is returned when a copy hook targets protected user configuration.
var ErrProtectedCopy = errors.New("copy hooks may not overwrite user configuration; use backed-up config_files")

// aliasName holds the names that bash, zsh and fish all take without quotes.
var aliasName = regexp.MustCompile(`^[A-Za-z0-9_.:,@%][A-Za-z0-9_.:,@%+-]*$`)

// reservedAliases are words of the shells' own syntax and the commands that
// startup lines are made of. bash and zsh already replace aliases while they
// read the startup file, so one with such a name would change the lines after it.
var reservedAliases = strings.Fields(`. : abbr alias and begin break builtin case command continue
	coproc declare do done elif else end esac eval exec exit export fi for foreach function if in
	local nocorrect noglob not or readonly repeat return select set setopt shift shopt source
	switch test then time typeset unalias unset until while`)

// HasShellActions reports whether the hook changes the shell startup file.
func (command InstallCommand) HasShellActions() bool {
	return len(command.ShellInit)+len(command.Path)+len(command.Alias) > 0
}

// validateAliases checks the names and values of the alias action.
func (command InstallCommand) validateAliases() error {
	for _, name := range slices.Sorted(maps.Keys(command.Alias)) {
		value := command.Alias[name]
		switch {
		case !aliasName.MatchString(name):
			return fmt.Errorf("invalid alias name %q: use letters, digits and _ . : , @ %% + -, and don't start with + or -", name)
		case slices.Contains(reservedAliases, name):
			return fmt.Errorf("invalid alias name %q: shell startup files use this word themselves", name)
		case strings.TrimSpace(value) == "":
			return fmt.Errorf("alias %q has no command", name)
		case strings.ContainsFunc(value, func(r rune) bool { return r != '\t' && (unicode.IsControl(r) || r == '\u2028' || r == '\u2029') }):
			return fmt.Errorf("alias %q must be a single line without control characters", name)
		}
	}
	return nil
}

// Validate rejects shell writes that bypass the managed rc editor.
func (command InstallCommand) Validate() error {
	if rawRCAppend.MatchString(command.Shell) {
		return fmt.Errorf("raw shell rc appends are not allowed; use declarative shell_init or path post-install actions, or alias for an alias")
	}
	if protectedUserConfig.MatchString(command.Shell) {
		return fmt.Errorf("raw hooks may not access user configuration outside managed actions; use declarative shell_init, path, alias or config_files")
	}
	if command.Copy != nil && protectedUserConfig.MatchString(command.Copy.Destination) {
		return ErrProtectedCopy
	}
	for shell, line := range command.ShellInit {
		if shell != "bash" && shell != "zsh" && shell != "fish" && shell != "powershell" {
			return fmt.Errorf("unsupported shell_init shell %q", shell)
		}
		if strings.ContainsAny(line, "\r\n") {
			return fmt.Errorf("shell_init for %s must be a single line", shell)
		}
	}
	if command.SystemdUser != nil {
		if err := command.SystemdUser.Validate(); err != nil {
			return err
		}
	}
	return command.validateAliases()
}

// ValidateShellActions validates package options and hooks on an install option.
func (opt InstallOption) ValidateShellActions() error {
	if len(opt.Packages()) > 0 || len(opt.Flags()) > 0 {
		// A provider with no known policy (offline before the registry was
		// cached, say) cannot have its options checked while loading the
		// catalog; resolving them again at install time refuses with the fix.
		if _, err := opt.ResolvePackages(); err != nil && !errors.Is(err, providers.ErrMissingPolicy) {
			return err
		}
	}
	return opt.Hooks.Validate()
}
