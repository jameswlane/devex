package channels

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// BackendKey is the config section that names a backend for an application.
const BackendKey = "backends"

// WithBackend decides how a new Docker Desktop on Windows runs Linux containers:
// as the config says, or with WSL 2 when that is there already. Otherwise the
// backend stays empty, and DevEx asks or stops. One that is installed keeps its
// own, because images and containers don't move to another backend.
func WithBackend(app types.CrossPlatformApp, prefs Preferences) (types.CrossPlatformApp, error) {
	app.Backend = ""
	if !app.TakesDockerBackend() || DesktopInstalled() {
		return app, nil
	}
	if backend, ok := lookupAppChannel(app, prefs.Backends); ok {
		backend = strings.ToLower(backend)
		if backend != types.BackendNone && !slices.Contains(types.DockerBackends, backend) {
			return app, fmt.Errorf("%s has no backend %q; set backends: {%s: ...} to %s", app.Name, backend, app.Name, strings.Join(types.DockerBackends, ", "))
		}
		app.Backend = backend
	} else if wslReady() {
		app.Backend = types.BackendWSL2
	}
	return app, nil
}

// WithBackend returns preferences that give app this backend.
func (p Preferences) WithBackend(app types.CrossPlatformApp, backend string) Preferences {
	p.Backends = maps.Clone(p.Backends)
	if p.Backends == nil {
		p.Backends = make(map[string]string)
	}
	p.Backends[normalizeAppKey(app.Name)] = backend
	return p
}

// DesktopInstalled reports whether this computer has Docker Desktop.
func DesktopInstalled() bool { return dockerdesktop.Installed() }

var (
	// A WSL that DevEx installs works only after a restart, so the first answer
	// holds for the whole run.
	wslReady = sync.OnceValue(func() bool { return dockerdesktop.WSLReady(context.Background()) })
)

// SetWindowsForTesting replaces what this computer reports about Docker Desktop
// and WSL, and returns a restore function.
func SetWindowsForTesting(docker, wsl bool) func() {
	restore, previous := dockerdesktop.SetInstalledForTesting(docker), wslReady
	wslReady = func() bool { return wsl }
	return func() {
		restore()
		wslReady = previous
	}
}
