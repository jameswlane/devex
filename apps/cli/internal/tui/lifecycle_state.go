package tui

import (
	"errors"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// lifecycleKeyPrefix stores whether DevEx finished an app's install lifecycle
// (pre-install, install, config files, post-install hooks and registration).
// Installed packages alone do not show that the hooks ran.
const lifecycleKeyPrefix = "installed-app-lifecycle:"

const (
	lifecycleComplete   = "complete"
	lifecycleIncomplete = "incomplete"
	// A binary on PATH cannot identify which of these channels left it behind.
	mixedChannels = "*"
)

func lifecycleKey(name string) string {
	return lifecycleKeyPrefix + strings.ToLower(strings.TrimSpace(name))
}

// LifecycleUnfinished reports whether DevEx started the app's install
// lifecycle and did not finish it, for example because a post-install hook
// failed or the run was interrupted. Such an app is not skipped as installed,
// even when its packages are present, so its hooks and registration are retried.
// Apps DevEx never started, such as ones installed outside DevEx, are not
// unfinished.
func LifecycleUnfinished(repo types.Repository, name string) bool {
	_, unfinished := unfinishedChannel(repo, name)
	return unfinished
}

func unfinishedChannel(repo types.Repository, name string) (string, bool) {
	if repo == nil {
		return "", false
	}
	marker, err := repo.Get(lifecycleKey(name))
	state, channel, _ := strings.Cut(marker, ":")
	return channel, err == nil && state == lifecycleIncomplete
}

// InstallUnfinished is LifecycleUnfinished for a selected app, except that a
// Docker daemon on Debian or Ubuntu that isn't docker-ce's is not DevEx's to
// retry: the user installed it after DevEx's own install failed.
func InstallUnfinished(repo types.Repository, app types.CrossPlatformApp) bool {
	channel, unfinished := unfinishedChannel(repo, app.Name)
	if !unfinished {
		return false
	}
	if channel != "" && !strings.EqualFold(channel, app.SelectedChannel()) {
		return true
	}
	opt := app.SelectedOption()
	if opt.Provider != "apt" || !installers.IsLinuxDockerOption(opt) || !installers.DockerDaemonPresent() {
		return true
	}
	return installers.DockerCEInstalled()
}

// RecordLifecycle stores whether the app's install lifecycle finished. Install
// paths record it as unfinished before the first hook runs and as finished
// after registration, so a failed or interrupted run is retried.
func RecordLifecycle(repo types.Repository, name string, complete bool) error {
	return recordChannelLifecycle(repo, name, "", complete)
}

// RecordChannelRemoval forces the next package step even if a binary remains.
func RecordChannelRemoval(repo types.Repository, name string) error {
	return recordChannelLifecycle(repo, name, mixedChannels, false)
}

func recordChannelLifecycle(repo types.Repository, name, channel string, complete bool) error {
	if repo == nil {
		return nil
	}
	value := lifecycleIncomplete
	if complete {
		value = lifecycleComplete
	} else {
		previous, unfinished := unfinishedChannel(repo, name)
		if unfinished && previous != "" && !strings.EqualFold(previous, channel) {
			channel = mixedChannels
		}
		if channel != "" {
			value += ":" + channel
		}
	}
	return repo.Set(lifecycleKey(name), value)
}

// ClearLifecycle forgets the lifecycle state when an app is removed.
func ClearLifecycle(repo types.Repository, name string) error {
	if repo == nil {
		return nil
	}
	return repo.Set(lifecycleKey(name), "")
}

// StartLifecycle records app's install lifecycle as unfinished and returns a
// function that takes the outcome of the install. An install that stopped at its
// system requirements changed nothing, so it doesn't stay unfinished: software
// the user installs before the next run is theirs, not a DevEx install to retry.
func StartLifecycle(repo types.Repository, app types.CrossPlatformApp) (settle func(error)) {
	name := app.Name
	previous, alreadyUnfinished := unfinishedChannel(repo, name)
	record := func(err error) {
		if err != nil {
			log.Warn("Could not record install state", "app", name, "error", err)
		}
	}
	record(recordChannelLifecycle(repo, name, app.SelectedChannel(), false))
	return func(installErr error) {
		if !errors.Is(installErr, system.ErrRequirementsFailed) {
			return
		}
		if alreadyUnfinished {
			record(recordChannelLifecycle(repo, name, previous, false))
		} else {
			record(ClearLifecycle(repo, name))
		}
	}
}

// SkippableInstalledApps returns the apps that are installed, without those
// whose DevEx lifecycle is unfinished, so they run it again instead of being
// skipped.
func SkippableInstalledApps(repo types.Repository, apps []types.CrossPlatformApp, installed map[string]bool) map[string]bool {
	result := make(map[string]bool, len(installed))
	for _, app := range apps {
		if installed[app.Name] && !InstallUnfinished(repo, app) {
			result[app.Name] = true
		}
	}
	return result
}
