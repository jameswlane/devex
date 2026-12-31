package installers

import (
	"context"
	"errors"
	"os/exec"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// DockerEnsureInstalledCommand is the plugin command used to check whether
// Docker is ready on Linux and to repair an existing Docker daemon without
// replacing its packages. 0.5.12 is the first release that reports Docker's real
// state, keeps an existing daemon and names conflicting packages.
const DockerEnsureInstalledCommand = "package-manager-docker@0.5.12 ensure-installed --add-user"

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
	dockerSetupRefusalForTesting  func(context.Context) error
	dockerDaemonPresentForTesting func() bool
	dockerCEInstalledForTesting   func() bool
)

// SetDockerReadyCheckForTesting replaces DockerReady for tests and returns a
// restore function.
func SetDockerReadyCheckForTesting(fn func(context.Context) (satisfied, known bool)) func() {
	prev := dockerReadyCheckForTesting
	dockerReadyCheckForTesting = fn
	return func() { dockerReadyCheckForTesting = prev }
}

// SetDockerSetupRefusalForTesting replaces DockerSetupRefusal for tests and
// returns a restore function.
func SetDockerSetupRefusalForTesting(fn func(context.Context) error) func() {
	prev := dockerSetupRefusalForTesting
	dockerSetupRefusalForTesting = fn
	return func() { dockerSetupRefusalForTesting = prev }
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

// SetDockerCEInstalledForTesting replaces DockerCEInstalled for tests and
// returns a restore function.
func SetDockerCEInstalledForTesting(fn func() bool) func() {
	prev := dockerCEInstalledForTesting
	dockerCEInstalledForTesting = fn
	return func() { dockerCEInstalledForTesting = prev }
}

// DockerCEInstalled reports whether dpkg has docker-ce, the engine package the
// catalog's apt option installs, in any state but removed.
func DockerCEInstalled() bool {
	if dockerCEInstalledForTesting != nil {
		return dockerCEInstalledForTesting()
	}
	out, err := exec.Command("dpkg-query", "-W", "-f=${db:Status-Status}", "docker-ce").Output() //nolint:noctx // instant local query, fixed argv
	status := strings.TrimSpace(string(out))
	return err == nil && status != "" && status != "not-installed" && status != "config-files"
}

// DockerReady asks package-manager-docker to describe
// `ensure-installed --add-user` without elevating. Planning and dry runs happen
// before plugins load, so they ask an already installed copy of the plugin, and
// neither they nor a context marked with WithoutPluginEnsure install or update
// one; a copy older than DockerEnsureInstalledCommand needs can't answer. When
// the plugin can't answer, a `docker info` that succeeds still counts as ready;
// anything else is unknown.
func DockerReady(ctx context.Context) (satisfied, known bool) {
	if dockerReadyCheckForTesting != nil {
		return dockerReadyCheckForTesting(ctx)
	}
	satisfied, known, _ = probeDocker(ctx)
	if !known && dockerInfoSucceeds(ctx) {
		return true, true
	}
	return satisfied, known
}

// DockerSetupRefusal returns the reason the Docker plugin gives for not setting
// up Docker on this host, such as a conflicting package, or nil when it would
// go ahead or can't answer.
func DockerSetupRefusal(ctx context.Context) error {
	if dockerSetupRefusalForTesting != nil {
		return dockerSetupRefusalForTesting(ctx)
	}
	_, _, refusal := probeDocker(ctx)
	return refusal
}

func probeDocker(ctx context.Context) (satisfied, known bool, refusal error) {
	if pluginBootstrap != nil {
		allowEnsure := !viper.GetBool("dry-run") && !pluginEnsureDisabled(ctx)
		return dockerReady(ctx, pluginBootstrap, allowEnsure)
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return false, false, nil //nolint:nilerr // without a home folder, Docker counts as not ready
	}
	manager := sdk.NewExecutableManager(devexpaths.ForHome(home).Plugins())
	manager.SetPluginFilter(security.PluginFilter(home))
	return dockerReady(ctx, localPluginDescriber{manager}, false)
}

// localPluginDescriber describes plugins that are already installed.
type localPluginDescriber struct {
	*sdk.ExecutableManager
}

func (localPluginDescriber) EnsurePluginVersionWithContext(context.Context, string, string) (sdk.PluginMetadata, error) {
	return sdk.PluginMetadata{}, errors.New("plugins are not loaded")
}

func (d localPluginDescriber) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	return d.ListPluginsWithContext(ctx)
}

type dockerPluginProbe interface {
	pluginSystemAccessDescriber
	installedPluginSource
}

func dockerInfoSucceeds(ctx context.Context) bool {
	probeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
	return exec.CommandContext(probeCtx, "docker", "info").Run() == nil
}

// dockerReady returns the plugin's refusal when the plugin ran and declined.
func dockerReady(ctx context.Context, plugins dockerPluginProbe, allowEnsure bool) (satisfied, known bool, refusal error) {
	pluginName, minVersion, req, err := BuildPluginCommandRequest(DockerEnsureInstalledCommand)
	if err != nil {
		return false, false, nil
	}
	if allowEnsure {
		if _, err := ensurePluginForDescribe(ctx, plugins, pluginName, minVersion); err != nil {
			return false, false, nil
		}
	} else if plugin, ok := plugins.InstalledPlugins(ctx)[pluginName]; !ok || !bootstrap.PluginSatisfies(plugin, minVersion) {
		return false, false, nil
	}
	describeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
	desc, err := plugins.DescribePlugin(describeCtx, pluginName, req)
	if err != nil {
		if describeCtx.Err() != nil || errors.Is(err, sdk.ErrDescribeUnsupported) {
			return false, false, nil
		}
		return false, false, err
	}
	return desc.AlreadySatisfied, true, nil
}
