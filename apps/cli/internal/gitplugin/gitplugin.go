// Package gitplugin is the CLI client for tool-git's global configuration commands.
package gitplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	Name       = "tool-git"
	MinVersion = "0.6.0"
)

// sudoVersions are the first releases that act as the user behind sudo. Older
// ones read and write root's Git configuration there.
var sudoVersions = map[string]string{
	Name:          "0.6.5",
	"tool-github": "0.1.7",
	"tool-gitlab": "0.1.7",
}

// SudoVersion returns the oldest release of plugin DevEx may run for the user
// behind sudo. It is empty when there is no such user or no such rule.
func SudoVersion(plugin string) string {
	if user, err := homeowner.InvokingUser(); err == nil && user == nil {
		return ""
	}
	return sudoVersions[plugin]
}

func requiredVersion() string {
	if version := SudoVersion(Name); version != "" {
		return version
	}
	return MinVersion
}

type Identity struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	NameSet  bool   `json:"name_set"`
	EmailSet bool   `json:"email_set"`
}

// Unavailable gives health, integrity and undo one hint when a Git plugin is
// missing or too old. The bootstrap error names setup flags these commands do
// not take, so it is kept only for other failures.
func Unavailable(plugin string, err error, required string) error {
	hint := fmt.Sprintf("install it with 'devex plugin install %s' (or 'devex plugin update %s' when it's older than %s)", plugin, plugin, required)
	switch {
	case errors.Is(err, bootstrap.ErrPluginNotInstalled):
		return fmt.Errorf("%s is not installed; %s", plugin, hint)
	case errors.Is(err, bootstrap.ErrPluginOutdated):
		return fmt.Errorf("%s is older than the required %s; %s", plugin, required, hint)
	}
	return fmt.Errorf("%s unavailable: %w", plugin, err)
}

// Probes and undo only use an installed provider. Setup can install or upgrade
// it separately after the user has accepted the plan.
func runInstalled(ctx context.Context, req sdk.Request, dest any) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	plugins, err := bootstrap.NewPluginBootstrap(true)
	if err != nil {
		return fmt.Errorf("initialize tool-git: %w", err)
	}
	required := requiredVersion()
	if _, err = plugins.EnsurePluginVersionWithContext(ctx, Name, required); err != nil {
		return Unavailable(Name, err, required)
	}
	resp, err := plugins.RunInstalledPlugin(ctx, Name, req, sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}})
	if failure := resp.Err(); failure != nil {
		return fmt.Errorf("tool-git %s: %w", req.Command, failure)
	}
	if err != nil {
		return fmt.Errorf("tool-git %s: %w", req.Command, err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Status != sdk.StatusInstalled {
		return fmt.Errorf("unexpected result from tool-git %s", req.Command)
	}
	if dest != nil {
		if err := json.Unmarshal(resp.Results[0].Data, dest); err != nil {
			return fmt.Errorf("read tool-git %s result: %w", req.Command, err)
		}
	}
	return nil
}

func ReadIdentity(ctx context.Context) (Identity, error) {
	req, _ := sdk.RequestFromArgs("identity", []string{"get"})
	var identity Identity
	err := runInstalled(ctx, req, &identity)
	return identity, err
}

func ExcludesFile(ctx context.Context) (string, error) {
	var data struct {
		Path string `json:"path"`
	}
	err := runInstalled(ctx, sdk.NewRequest("excludes-file"), &data)
	return data.Path, err
}

func Restore(ctx context.Context, key, value, installed string, unset bool) (string, error) {
	req := sdk.NewRequest("identity")
	fields := map[string]any{"id": "set", "key": key, "value": value, "unset": unset}
	if installed != "" {
		fields["installed"] = installed
	}
	item, err := sdk.MarshalItem(fields)
	if err != nil {
		return "", err
	}
	req.Items = []json.RawMessage{item}
	var report struct {
		Message string `json:"message"`
	}
	err = runInstalled(ctx, req, &report)
	return report.Message, err
}
