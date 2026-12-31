package commands_test

import (
	"bytes"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Status on an uninitialized profile", func() {
	var (
		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		// The bundled git entry installs with apt on Linux only.
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"}))
		// No configuration and no tracked applications, as before devex init.
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), Catalog: &catalog.Result{}}
	})

	It("resolves --app names from the bundled catalog", func() {
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", "git", "--format", "json"})

		err := cmd.Execute()
		if err != nil {
			Expect(err.Error()).NotTo(ContainSubstring("not known to DevEx"))
		}
		var results []status.AppStatus
		Expect(json.Unmarshal(stdout.Bytes(), &results)).To(Succeed(), stdout.String())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Name).To(Equal("git"))
		Expect(results[0].InstallMethod).To(Equal("apt"))
	})

	It("resolves --app names from the bundled catalog with --fix", func() {
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		cmd.SetArgs([]string{"--app", "git", "--fix"})

		var err error
		output := captureStatusStdout(func() { err = cmd.Execute() })
		if err != nil {
			Expect(err.Error()).NotTo(ContainSubstring("not known to DevEx"))
		}
		Expect(output).To(MatchRegexp(`(?m)^git\s+\S+\s+.*apt`))
	})

	It("still reports names that are in no catalog as unknown", func() {
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", "no-such-devex-app", "--format", "json"})

		err := cmd.Execute()
		Expect(err).To(MatchError(ContainSubstring("1 requested application(s) are not known to DevEx")))
	})

	Context("when a check cannot load its package-manager plugin", func() {
		BeforeEach(func() {
			Expect(repo.SaveApp(types.AppConfig{BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: "nosuchmanager"})).To(Succeed())
		})

		It("says which plugin to install", func() {
			cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			cmd.SetArgs([]string{"--app", "tool"})

			captureStatusStdout(func() { _ = cmd.Execute() })
			Expect(stderr.String()).To(ContainSubstring("devex plugin install package-manager-nosuchmanager"))
		})

		It("says which plugin to install with --fix", func() {
			cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			cmd.SetArgs([]string{"--app", "tool", "--fix"})

			captureStatusStdout(func() { _ = cmd.Execute() })
			Expect(stderr.String()).To(ContainSubstring("devex plugin install package-manager-nosuchmanager"))
		})
	})
})
