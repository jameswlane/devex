// Package installpreview asks plugins what installing an application would do,
// for the dry runs of install and setup, and tells a plugin that refuses an
// application from one that can't describe its work.
package installpreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Timeout bounds how long a dry run waits for one plugin.
const Timeout = 30 * time.Second

// WithTimeout starts the clock for a plugin preview. Tests can expire it immediately.
var WithTimeout = context.WithTimeout

// ErrTimeout means only the preview expired. The caller may still continue.
var ErrTimeout = errors.New("plugin preview timed out")

// Run distinguishes the preview deadline from parent cancellation and plugin errors.
func Run(parent context.Context, limit time.Duration, describe func(context.Context) (sdk.Description, error)) (sdk.Description, error) {
	if err := parent.Err(); err != nil {
		return sdk.Description{}, err
	}
	ctx, cancel := WithTimeout(parent, limit)
	defer cancel()
	desc, err := describe(ctx)
	if parent.Err() != nil {
		return sdk.Description{}, parent.Err()
	}
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && interrupted(err) {
		return sdk.Description{}, ErrTimeout
	}
	return desc, err
}

func interrupted(err error) bool {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if len(exit.Stderr) > 0 || strings.Contains(err.Error(), exit.Error()+": ") {
			return false
		}
		// CommandContext terminates the process with status 1 on Windows.
		return exit.ProcessState == nil || exit.ExitCode() < 0 || (runtime.GOOS == "windows" && exit.ExitCode() == 1)
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// TimeoutNote explains why a dry run has no description.
func TimeoutNote(limit time.Duration) string {
	return fmt.Sprintf("the plugin did not answer within %s. Try again", limit)
}

// ErrOwnInstall marks an app that DevEx installs with its own script or hooks.
var ErrOwnInstall = errors.New("no plugin installs this application")

// RefusedError is an application, or an operation, that its plugin refuses, so
// the real run would fail. Its text holds no secret the plugin was sent.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// AppsError ends a dry run in which applications would fail.
type AppsError struct{ Names []string }

func (e *AppsError) Error() string {
	return "these applications would fail: " + strings.Join(e.Names, ", ")
}

// Result returns the error a dry run ends with when the apps in names would fail.
func Result(names []string) error {
	if len(names) == 0 {
		return nil
	}
	return &AppsError{Names: names}
}

// Prepare finds the plugins that install apps, all at once.
func Prepare(ctx context.Context, plugins *bootstrap.PreviewPlugins, apps []types.CrossPlatformApp) {
	needs := map[string][]string{}
	for _, app := range apps {
		// Building the request names the plugin. An app it can't be built for
		// is reported when that app is described.
		_, _, _ = installers.InstallRequest(app, func(name, minVersion string) (sdk.PluginMetadata, error) {
			needs[name] = append(needs[name], minVersion)
			return sdk.PluginMetadata{}, nil
		})
	}
	plugins.Prepare(ctx, needs)
}

// Describe asks app's plugin what installing app changes, and returns the
// plugin even when it can't say. The error is a *RefusedError when the install
// would fail. settings are the run's plugin settings, whose secrets are
// redacted. replaces is set for an app that first removes another channel.
func Describe(ctx context.Context, plugins *bootstrap.PreviewPlugins, app types.CrossPlatformApp, settings map[string]map[string]any, replaces bool) (sdk.Description, sdk.PluginInfo, error) {
	var info sdk.PluginInfo
	if plugins == nil {
		return sdk.Description{}, info, bootstrap.ErrPluginNotInstalled
	}
	opt := app.SelectedOption()
	redact := Redactor(opt, settings)
	var missing error
	plugin, req, err := installers.InstallRequest(app, func(name, minVersion string) (sdk.PluginMetadata, error) {
		metadata, err := plugins.Metadata(name, minVersion)
		info, missing = metadata.PluginInfo, err
		return metadata, err
	})
	if err != nil && missing == nil {
		// DevEx can't ask for this install, and the install can't either.
		return sdk.Description{}, info, &RefusedError{oneLine(redact(err.Error()))}
	}
	if err == nil && plugin == "" {
		err = ErrOwnInstall
		if opt.Provider != "script" && !opt.IsHookDrivenCurlpipe() {
			// The provider isn't known here, as offline before the first install.
			err = bootstrap.ErrPluginNotInstalled
		}
	}
	if err != nil {
		return sdk.Description{}, info, err
	}
	description, err := Run(ctx, Timeout, func(ctx context.Context) (sdk.Description, error) {
		if ctx.Err() != nil {
			return sdk.Description{}, ctx.Err()
		}
		if opt.IsVisualStudio() {
			return installers.DescribeVisualStudio(ctx, plugins.Source(plugin), req)
		}
		var opts sdk.PluginRunOptions
		if len(opt.Hooks.PreInstall) > 0 {
			// A hook may still change files that a refusal would be about.
			opts.Env = []string{"DEVEX_PRE_INSTALL_HOOKS=1"}
		}
		req.Options.AllowPartial = true
		return plugins.Source(plugin).DescribePluginWithOptions(ctx, plugin, req, opts)
	})
	if err != nil {
		return sdk.Description{}, info, Refusal(err, redact, app.Name)
	}
	if description.Partial {
		if err := plugins.CheckPartial(description); err != nil {
			return description, info, &RefusedError{err.Error()}
		}
	}
	if reason := NotedRefusals(description, redact, app.Name)[app.Name]; reason != "" {
		return sdk.Description{}, info, &RefusedError{reason}
	}
	if reason := replacedSourceRefusal(description, redact, app.Name); reason != "" && !replaces {
		return sdk.Description{}, info, &RefusedError{reason}
	}
	return description, info, nil
}

// Redactor returns the redaction of plugin text about a request made from
// plan: the one the rest of a dry run uses, which also hides addresses.
func Redactor(plan any, settings map[string]map[string]any) func(string) string {
	return state.AuditRedactor(struct {
		Plan    any
		Plugins map[string]map[string]any
	}{plan, settings})
}

// Refusal returns err, from asking a plugin to describe a request for items, as
// a *RefusedError when the plugin answered that it refuses the request. A
// plugin that can't describe its work, that crashed or that didn't answer in
// time says nothing about the install, so err stays as it is.
func Refusal(err error, redact func(string) string, items ...string) error {
	var exit *exec.ExitError
	if err == nil || errors.Is(err, sdk.ErrDescribeUnsupported) || errors.Is(err, sdk.ErrNoPluginResults) || !errors.As(err, &exit) || exit.ExitCode() <= 0 {
		return err
	}
	_, text, found := strings.Cut(err.Error(), exit.Error()+": ")
	if !found {
		return err
	}
	// The SDK repeats an error about the whole request for every item.
	var reasons []string
	for line := range strings.SplitSeq(text, "\n") {
		for _, item := range items {
			if rest, ok := strings.CutPrefix(line, item+": "); ok {
				line = rest
				break
			}
		}
		if line = oneLine(redact(line)); line != "" && !slices.Contains(reasons, line) {
			reasons = append(reasons, line)
		}
	}
	if len(reasons) == 0 {
		return err
	}
	return &RefusedError{strings.Join(reasons, "; ")}
}

// NotedRefusals returns, by item, the reasons a plugin gives in its notes for
// failing single items of a request it otherwise accepts.
func NotedRefusals(description sdk.Description, redact func(string) string, items ...string) map[string]string {
	refused := map[string]string{}
	for _, note := range description.Notes {
		for _, item := range items {
			if reason, ok := strings.CutPrefix(note, item+" would fail: "); ok {
				refused[item] = oneLine(redact(reason))
			}
		}
	}
	return refused
}

// replacedSourceRefusal returns the note that installing app fails as long as
// a package source of another channel is there. Switching channels removes it.
func replacedSourceRefusal(description sdk.Description, redact func(string) string, app string) string {
	for _, note := range description.Notes {
		if strings.HasSuffix(note, fmt.Sprintf(": installing %s fails unless that source is removed first", app)) {
			return oneLine(redact(note))
		}
	}
	return ""
}

// FailedDependency returns the first of app's dependencies in this run that
// would fail, or "". The real run then doesn't install app either.
func FailedDependency(app string, dependencies map[string][]string, failed []string) string {
	for _, dependency := range dependencies[app] {
		if slices.Contains(failed, dependency) {
			return dependency
		}
	}
	return ""
}

// ItemNames returns the ids of a request's items.
func ItemNames(req sdk.Request) []string {
	var names []string
	for _, raw := range req.Items {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &item) == nil && item.ID != "" {
			names = append(names, item.ID)
		}
	}
	return names
}

// oneLine keeps text from a plugin on one line, without escape sequences.
func oneLine(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
}
