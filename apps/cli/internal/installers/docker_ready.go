package installers

import (
	"context"
	"errors"
	"os/exec"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// DockerEnsureInstalledCommand is the plugin command used to check whether
// Docker is ready on Linux and to repair an existing Docker daemon without
// replacing its packages.
const DockerEnsureInstalledCommand = "package-manager-docker@0.1.9 ensure-installed --add-user"

type noPluginEnsureKey struct{}

// WithoutPluginEnsure returns a context that forbids installing or updating
// plugins during read-only probes such as dependency planning.
func WithoutPluginEnsure(ctx context.Context) context.Context {
	return context.WithValue(ctx, noPluginEnsureKey{}, true)
}

func pluginEnsureDisabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	disabled, _ := ctx.Value(noPluginEnsureKey{}).(bool)
	return disabled
}

var (
	dockerReadyCheckForTesting    func(context.Context) (satisfied, known bool)
	dockerDaemonPresentForTesting func() bool
)

// SetDockerReadyCheckForTesting replaces DockerReady for tests and returns a
// restore function.
func SetDockerReadyCheckForTesting(fn func(context.Context) (satisfied, known bool)) func() {
	prev := dockerReadyCheckForTesting
	dockerReadyCheckForTesting = fn
	return func() { dockerReadyCheckForTesting = prev }
}

// SetDockerDaemonPresentForTesting replaces DockerDaemonPresent for tests and
// returns a restore function.
func SetDockerDaemonPresentForTesting(fn func() bool) func() {
	prev := dockerDaemonPresentForTesting
	dockerDaemonPresentForTesting = fn
	return func() { dockerDaemonPresentForTesting = prev }
}

// IsLinuxDockerOption reports whether opt installs Docker on Linux, where the
// Docker plugin's readiness probe decides whether Docker is usable instead of
// a plain binary check. macOS and Windows run Docker Desktop, which has no
// daemon for DevEx to start.
func IsLinuxDockerOption(opt types.InstallOption) bool {
	return types.CatalogOS() == "linux" && opt.InstalledBinary() == "docker"
}

// DockerDaemonPresent reports whether a dockerd executable exists on PATH or
// in the standard Unix system binary directories (/usr/local/sbin, /usr/sbin,
// /sbin).
func DockerDaemonPresent() bool {
	if dockerDaemonPresentForTesting != nil {
		return dockerDaemonPresentForTesting()
	}
	_, err := presence.DefaultLookPath("dockerd")
	return err == nil
}

// DockerReady asks package-manager-docker to describe
// `ensure-installed --add-user` without elevating. Planning and dry runs happen
// before plugins load, so they ask an already installed copy of the plugin, and
// neither they nor a context marked with WithoutPluginEnsure install or update
// one. When the plugin can't answer, a `docker info` that succeeds still counts
// as ready; anything else is unknown.
func DockerReady(ctx context.Context) (satisfied, known bool) {
	if dockerReadyCheckForTesting != nil {
		return dockerReadyCheckForTesting(ctx)
	}
	if pluginBootstrap != nil {
		allowEnsure := !viper.GetBool("dry-run") && !pluginEnsureDisabled(ctx)
		satisfied, known = dockerReady(ctx, pluginBootstrap, allowEnsure)
	} else if home, err := utils.GetHomeDir(); err == nil {
		manager := sdk.NewExecutableManager(devexpaths.ForHome(home).Plugins())
		manager.SetPluginFilter(security.PluginFilter(home))
		satisfied, known = dockerReady(ctx, localPluginDescriber{manager}, false)
	}
	if !known && dockerInfoSucceeds(ctx) {
		return true, true
	}
	return satisfied, known
}

// localPluginDescriber describes plugins that are already installed.
type localPluginDescriber struct {
	*sdk.ExecutableManager
}

func (localPluginDescriber) EnsurePluginVersionWithContext(context.Context, string, string) (sdk.PluginMetadata, error) {
	return sdk.PluginMetadata{}, errors.New("plugins are not loaded")
}

func dockerInfoSucceeds(ctx context.Context) bool {
	probeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
	return exec.CommandContext(probeCtx, "docker", "info").Run() == nil
}

func dockerReady(ctx context.Context, plugins pluginSystemAccessDescriber, allowEnsure bool) (satisfied, known bool) {
	if plugins == nil {
		return false, false
	}
	pluginName, minVersion, req, err := BuildPluginCommandRequest(DockerEnsureInstalledCommand)
	if err != nil {
		return false, false
	}
	if allowEnsure {
		if _, err := ensurePluginForDescribe(ctx, plugins, pluginName, minVersion); err != nil {
			return false, false
		}
	}
	describeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
	desc, err := plugins.DescribePlugin(describeCtx, pluginName, req)
	if err != nil {
		return false, false
	}
	return desc.AlreadySatisfied, true
}
