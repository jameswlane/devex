package commands

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Undo and status plugin bootstrap", func() {
	var (
		settings config.CrossPlatformSettings
		output   bytes.Buffer
		requests atomic.Int32
	)
	executeRoot := func(args ...string) error {
		output.Reset()
		root := NewRootCmd("test", mocks.NewMockRepository(), settings)
		root.SetOut(&output)
		root.SetErr(&output)
		root.SetArgs(args)
		return root.ExecuteContext(context.Background())
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_DRY_RUN", "DEVEX_CONFIG", "DEVEX_OFFLINE", "DEVEX_SKIP_PLUGIN_DOWNLOAD", "DEVEX_FORMAT", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "DEVEX_CONFIG_DIR", "DEVEX_STATE_DIR", "DEVEX_DATA_DIR"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("DEVEX_NO_UPDATE_CHECK", "1")
		settings = config.CrossPlatformSettings{HomeDir: home}
		requests.Store(0)
		// Any registry request fails the contract: these commands only read local state.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "unexpected registry request", http.StatusInternalServerError)
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
		// Use the production provider loader, which may fetch the registry index.
		DeferCleanup(providers.UnpinForTesting())
		bootstrap.ReloadProvidersForTesting()
		DeferCleanup(bootstrap.ReloadProvidersForTesting)
	})

	It("lists undo operations without contacting the registry", func() {
		// A named stack provider makes configuration validation look providers up.
		configPath := filepath.Join(settings.HomeDir, "stack.yaml")
		Expect(os.WriteFile(configPath, []byte("stack:\n  vcs-host: github\n"), 0o600)).To(Succeed())
		Expect(executeRoot("undo", "--list", "--config", configPath)).To(Succeed())
		Expect(executeRoot("undo", "--status", "--config", configPath)).To(Succeed())
		Expect(requests.Load()).To(BeZero())
		Expect(devexpaths.ForHome(settings.HomeDir).Plugins()).NotTo(BeAnExistingFile())
	})

	It("reports interactive status without contacting the registry", func() {
		Expect(executeRoot("status")).To(Succeed())
		Expect(executeRoot("status", "--all")).To(Succeed())
		Expect(requests.Load()).To(BeZero())
	})
})
