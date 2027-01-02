package agentapi

import (
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// OpenBackend returns the Docker Desktop in the plan whose backend nothing
// decided: neither the config nor a WSL 2 that is there already.
func OpenBackend(apps []types.CrossPlatformApp) (types.CrossPlatformApp, bool) {
	i := slices.IndexFunc(apps, func(app types.CrossPlatformApp) bool {
		return app.Backend == "" && app.TakesDockerBackend()
	})
	if i < 0 || channels.DesktopInstalled() {
		return types.CrossPlatformApp{}, false
	}
	return apps[i], true
}
