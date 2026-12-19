package commands

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
)

// Specs never consult host sudo credentials unless they ask for the real check.
var _ = BeforeEach(func() {
	previous := authorizeApplicationInstall
	authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
	DeferCleanup(func() { authorizeApplicationInstall = previous })
})
