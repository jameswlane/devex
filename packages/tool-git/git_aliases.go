package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type aliasPair struct {
	name    string
	command string
}

func (p *GitPlugin) extractCustomAliases(items []GitItem, settings GitSettings) []aliasPair {
	var pairs []aliasPair
	if settings.Alias != "" || settings.Command != "" {
		pairs = append(pairs, aliasPair{name: settings.Alias, command: settings.Command})
	}
	for name, cmd := range settings.Aliases {
		pairs = append(pairs, aliasPair{name: name, command: cmd})
	}
	for _, item := range items {
		name := item.Alias
		if name == "" {
			name = item.Key
		}
		if name == "" {
			name = item.ID
		}
		cmd := item.Command
		if cmd == "" {
			cmd = item.Value
		}
		if name != "" || cmd != "" {
			pairs = append(pairs, aliasPair{name: name, command: cmd})
		}
	}
	return pairs
}

// handleAliases installs useful Git aliases or custom aliases via protocol v2.
//
// Without --defaults, configured custom aliases are set as given (overwriting
// existing values). With --defaults, nothing is overwritten: configured custom
// aliases are set only when missing, then the recommended aliases are applied
// with the same rule. Custom aliases go first, so they win over a recommended
// alias of the same name.
func (p *GitPlugin) handleAliases(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	if err := p.ensureGitAvailable(); err != nil {
		return nil, err
	}

	custom := p.extractCustomAliases(items, settings)
	for _, pair := range custom {
		if err := p.validateValues(pair.name, pair.command); err != nil {
			return nil, err
		}
		if err := p.validateAliasName(pair.name); err != nil {
			return nil, err
		}
		if err := p.validateAliasCommand(pair.command); err != nil {
			return nil, err
		}
	}

	if len(custom) == 0 && !settings.Defaults {
		fmt.Println("No aliases installed. Use 'tool-git aliases --defaults' to install the recommended aliases.")
		return []sdk.Result{{Item: "aliases", Status: sdk.StatusSkipped}}, nil
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(custom)+1)
		for _, pair := range custom {
			results = append(results, sdk.Result{
				Item:   pair.name,
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{{
					Kind:   "git-alias",
					Action: "set",
					Name:   "alias." + pair.name,
				}},
			})
		}
		if settings.Defaults {
			results = append(results, sdk.Result{
				Item:   "aliases",
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{{
					Kind:   "git-alias",
					Action: "set",
					Name:   "defaults",
				}},
			})
		}
		return results, nil
	}

	results := make([]sdk.Result, 0, len(custom)+1)
	for _, pair := range custom {
		result := sdk.Result{Item: pair.name, Status: sdk.StatusInstalled}
		if settings.Defaults {
			set, err := p.setGlobalConfigIfUnset(ctx, "alias."+pair.name, pair.command)
			if err != nil {
				return results, err
			}
			if !set {
				result.Status = sdk.StatusSkipped
				results = append(results, result)
				continue
			}
		} else if err := p.setCustomAlias(ctx, pair.name, pair.command); err != nil {
			return results, err
		}
		result.Changes = []sdk.Change{{
			Kind:   "git-alias",
			Action: "set",
			Name:   "alias." + pair.name,
		}}
		results = append(results, result)
	}

	if !settings.Defaults {
		return results, nil
	}

	fmt.Println("Installing Git aliases...")

	aliases := p.GetGitAliases()

	installed := 0
	var refused refusedSettings
	var changes []sdk.Change
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		key := fmt.Sprintf("alias.%s", alias)
		set, err := p.setGlobalConfigIfUnset(ctx, key, aliases[alias])
		if err != nil {
			fmt.Printf("Warning: failed to install alias '%s': %v\n", alias, err)
			refused.add(alias, err)
		} else if set {
			installed++
			changes = append(changes, sdk.Change{
				Kind:   "git-alias",
				Action: "set",
				Name:   key,
			})
		}
	}

	if err := refused.err("Git aliases"); err != nil {
		return append(results, sdk.Result{ //nolint:nilerr // the result carries the error
			Item:    "aliases",
			Status:  sdk.StatusFailed,
			Error:   err.Error(),
			Changes: changes,
		}), nil
	}

	fmt.Printf("\nInstalled %d git aliases!\n", installed)
	fmt.Println("Use 'git la' to list all aliases")

	return append(results, sdk.Result{
		Item:    "aliases",
		Status:  sdk.StatusInstalled,
		Changes: changes,
	}), nil
}

// setCustomAlias sets a custom git alias.
func (p *GitPlugin) setCustomAlias(ctx context.Context, aliasName, aliasCommand string) error {
	if err := p.validateAliasName(aliasName); err != nil {
		return err
	}
	if err := p.validateAliasCommand(aliasCommand); err != nil {
		return err
	}
	return runGit(ctx, "config", "--global", fmt.Sprintf("alias.%s", aliasName), aliasCommand)
}

func (p *GitPlugin) validateAliasName(name string) error {
	if name == "" {
		return fmt.Errorf("alias name cannot be empty")
	}
	if strings.Contains(name, " ") {
		return fmt.Errorf("alias name cannot contain spaces")
	}
	return nil
}

func (p *GitPlugin) validateAliasCommand(command string) error {
	if command == "" {
		return fmt.Errorf("alias command cannot be empty")
	}
	return nil
}

// GetGitAliases returns a comprehensive set of useful Git aliases.
func (p *GitPlugin) GetGitAliases() map[string]string {
	return map[string]string{
		// Basic shortcuts
		"st": "status",
		"co": "checkout",
		"br": "branch",
		"ci": "commit",
		"cp": "cherry-pick",
		"cl": "clone",
		"dc": "diff --cached",

		// Staging operations
		"unstage":  "reset HEAD --",
		"assume":   "update-index --assume-unchanged",
		"unassume": "update-index --no-assume-unchanged",
		"assumed":  "!git ls-files -v | grep ^h | cut -c 3-",

		// Log and history
		"last": "log -1 HEAD",
		"lg":   "log --oneline --graph --decorate",
		"lga":  "log --oneline --graph --decorate --all",
		"ll":   "log --pretty=format:'%C(yellow)%h%Cred%d %Creset%s%Cblue [%cn]' --decorate --numstat",
		"ls":   "log --pretty=format:'%C(yellow)%h%Cred%d %Creset%s%Cblue [%cn]' --decorate",
		"lds":  "log --pretty=format:'%C(yellow)%h %ad%Cred%d %Creset%s%Cblue [%cn]' --decorate --date=short",
		"le":   "log --oneline --decorate",

		// Diff operations
		"dl":    "!git ll -1",
		"dlc":   "diff --cached HEAD^",
		"dr":    "!f() { git diff \"$1\"^..\"$1\"; }; f",
		"lc":    "!f() { git ll \"$1\"^..\"$1\"; }; f",
		"diffr": "!f() { git diff \"$1\"^..\"$1\"; }; f",

		// Reset operations
		"r":   "reset",
		"r1":  "reset HEAD^",
		"r2":  "reset HEAD^^",
		"rh":  "reset --hard",
		"rh1": "reset HEAD^ --hard",
		"rh2": "reset HEAD^^ --hard",

		// Search and find
		"f":   "!git ls-files | grep -i",
		"gra": "!f() { A=$(pwd) && TOPLEVEL=$(git rev-parse --show-toplevel) && cd $TOPLEVEL && git grep --full-name -In $1 | xargs -I{} echo $TOPLEVEL/{} && cd $A; }; f",

		// Branch management
		"done": "!f() { git branch | grep \"$1\" | cut -c 3- | grep -v done | xargs -I{} git branch -m {} done-{}; }; f",

		// Merge conflict resolution
		"ours":   "!f() { git co --ours $@ && git add $@; }; f",
		"theirs": "!f() { git co --theirs $@ && git add $@; }; f",

		// Utility
		"la":     "!git config -l | grep alias | cut -c 7-",
		"visual": "!gitk",

		// SVN integration (for legacy projects)
		"svnr": "svn rebase",
		"svnd": "svn dcommit",
		"svnl": "svn log --oneline --show-commit",
	}
}
