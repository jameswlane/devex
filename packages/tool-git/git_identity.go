package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
)

// A restore item carries exactly one Git key. Its value may be empty,
// or contain whitespace that must survive the round trip through history.
type identityChange struct {
	Kind        string `json:"kind"`
	Description string `json:"description"`
	Key         string `json:"key"`
	Value       string `json:"value,omitempty"`
	Unset       bool   `json:"unset,omitempty"`
	Installed   string `json:"installed,omitempty"`
}

type gitConfigReport struct {
	Changes []string         `json:"changes"`
	Undo    []identityChange `json:"undo"`
	Message string           `json:"message,omitempty"`
}

func newGitConfigReport() gitConfigReport {
	return gitConfigReport{Changes: []string{}, Undo: []identityChange{}}
}

func (r *gitConfigReport) record(previous identityChange, action string) {
	r.Changes = append(r.Changes, previous.Description+" "+action)
	r.Undo = append(r.Undo, previous)
}

func gitExited(err error, status int) bool {
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == status
}

func readGlobal(ctx context.Context, key string) (string, bool, error) {
	out, err := sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--get", key)
	if err == nil {
		return strings.TrimSuffix(out, "\n"), true, nil
	}
	if gitExited(err, 1) && ctx.Err() == nil {
		return "", false, nil
	}
	return "", false, fmt.Errorf("read global Git %s: %w", key, err)
}

func printGlobal(key, value string, set bool) {
	if !set {
		value = "(unset)"
	}
	fmt.Printf("%s: %s\n", key, value)
}

func (p *GitPlugin) handleExcludesFile(ctx context.Context, _ *sdk.CommandContext, _ []GitItem, _ GitSettings) ([]sdk.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, p.GetTimeout("shell"))
	defer cancel()
	path, set, err := readGlobal(ctx, "core.excludesfile")
	if err != nil {
		return nil, err
	}
	printGlobal("core.excludesfile", path, set)
	data, _ := json.Marshal(map[string]string{"path": path})
	return []sdk.Result{{Item: "excludes-file", Status: sdk.StatusInstalled, Data: data}}, nil
}

func identityPlan(items []GitItem, settings GitSettings) ([]identityChange, error) {
	if len(items) != 1 {
		return nil, fmt.Errorf("identity requires get or set")
	}
	item := items[0]
	switch item.ID {
	case "get":
		return nil, nil
	case "set":
		// Resolve the requested fields below.
	default:
		return nil, fmt.Errorf("identity requires get or set")
	}
	// Restoring a single key must never pick up the other key from provider defaults.
	if item.Key != "" {
		if item.Unset && item.Value != "" {
			return nil, fmt.Errorf("cannot unset a Git identity key and provide a value")
		}
		// Aliases and configured settings are only created when absent. Their
		// restore records can remove a key, never write a value for anything
		// except user.name and user.email.
		alias, isAlias := strings.CutPrefix(item.Key, "alias.")
		identity := (item.Key == "user.name" || item.Key == "user.email") && item.Installed == ""
		// Alias commands may hold control characters that settings reject.
		removable := gitsettings.CheckKey(item.Key) == nil && gitsettings.CheckValue(item.Key, item.Installed) == nil
		if isAlias {
			removable = aliasKey.MatchString(alias) && item.Installed != "" && !strings.ContainsAny(item.Installed, "\x00\r\n")
		}
		removeSetting := item.Unset && item.Value == "" && removable
		if !identity && !removeSetting {
			return nil, fmt.Errorf("invalid Git identity key %q", item.Key)
		}
		return []identityChange{{Key: item.Key, Value: item.Value, Unset: item.Unset, Installed: item.Installed}}, nil
	}
	var changes []identityChange
	if settings.Name != "" {
		changes = append(changes, identityChange{Key: "user.name", Value: settings.Name})
	}
	if settings.Email != "" {
		changes = append(changes, identityChange{Key: "user.email", Value: settings.Email})
	}
	if len(changes) == 0 || item.Unset || item.Installed != "" {
		return nil, fmt.Errorf("identity set requires name, email or an identity key to restore")
	}
	return changes, nil
}

func (p *GitPlugin) handleIdentity(ctx context.Context, cc *sdk.CommandContext, items []GitItem, settings GitSettings) ([]sdk.Result, error) {
	plan, err := identityPlan(items, settings)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.GetTimeout("shell"))
	defer cancel()
	if items[0].ID == "get" {
		name, nameSet, err := readGlobal(ctx, "user.name")
		if err != nil {
			return nil, err
		}
		email, emailSet, err := readGlobal(ctx, "user.email")
		if err != nil {
			return nil, err
		}
		printGlobal("user.name", name, nameSet)
		printGlobal("user.email", email, emailSet)
		data, _ := json.Marshal(map[string]any{"name": name, "email": email, "name_set": nameSet, "email_set": emailSet})
		return []sdk.Result{{Item: "get", Status: sdk.StatusInstalled, Data: data}}, nil
	}
	result := sdk.Result{Item: "set", Status: sdk.StatusInstalled}
	report := newGitConfigReport()
	for _, change := range plan {
		action := "set"
		if change.Unset {
			action = "unset"
		}
		if cc.Options.DryRun {
			result.Status = sdk.StatusPlanned
		} else {
			changed, writeErr := change.apply(ctx, &report, action)
			if writeErr != nil {
				err = writeErr
				result.Status = sdk.StatusFailed
				result.Error = err.Error()
				break
			}
			if !changed {
				continue
			}
		}
		result.Changes = append(result.Changes, sdk.Change{Kind: "git-config", Action: action, Name: change.Key})
	}
	result.Data, _ = json.Marshal(report)
	return []sdk.Result{result}, err
}

func (change identityChange) apply(ctx context.Context, report *gitConfigReport, action string) (bool, error) {
	if change.Installed != "" {
		return change.removeSetting(ctx, report)
	}
	key := change.Key
	value, set, err := readGlobal(ctx, key)
	if err != nil || (!set && change.Unset) || (set && !change.Unset && value == change.Value) {
		return false, err
	}
	previous := identityChange{Kind: "git-config", Description: "Global Git " + key, Key: key, Value: value, Unset: !set}
	if change.Unset {
		_, err = sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--unset", key)
		// Status 5 can mean a concurrent removal or several values. Never delete all.
		if gitExited(err, 5) {
			_, check := sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--get-all", key)
			if gitExited(check, 1) && ctx.Err() == nil {
				return false, nil
			}
			if check != nil {
				return false, fmt.Errorf("check remaining Git %s values: %w", key, check)
			}
			return false, severalValuesError(key)
		}
	} else {
		_, err = sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--", key, change.Value)
	}
	if err != nil {
		return false, fmt.Errorf("update global Git %s: %w", key, err)
	}
	report.record(previous, action)
	return true, nil
}

func severalValuesError(key string) error {
	return fmt.Errorf("global Git %s now has several values; review them with git config --global --get-all %s and remove unwanted entries before retrying", key, key)
}

// Check all values first: a value-filtered unset alone can delete one entry
// from a multi-valued key. Match literally during the write, too, in case
// the user edits the setting between the read and the unset.
func (change identityChange) removeSetting(ctx context.Context, report *gitConfigReport) (bool, error) {
	key := change.Key
	out, err := sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--null", "--get-all", key)
	if gitExited(err, 1) && ctx.Err() == nil {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read global Git %s: %w", key, err)
	}
	if strings.Count(out, "\x00") > 1 {
		return false, severalValuesError(key)
	}
	if strings.TrimSuffix(out, "\x00") == change.Installed {
		_, err = sdk.ExecCommandOutputWithContext(ctx, "git", "config", "--global", "--unset", "--fixed-value", "--", key, change.Installed)
		if err == nil {
			report.Changes = append(report.Changes, "Global Git "+key+" unset")
			return true, nil
		}
		if !gitExited(err, 5) {
			return false, fmt.Errorf("update global Git %s: %w", key, err)
		}
		// A concurrent removal is already the requested state.
		value, set, err := readGlobal(ctx, key)
		if err != nil || !set {
			return false, err
		}
		if value == change.Installed {
			return false, severalValuesError(key)
		}
	}
	report.Message = "Preserved global Git " + key + " because it changed after setup"
	return false, nil
}
