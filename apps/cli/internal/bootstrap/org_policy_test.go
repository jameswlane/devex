package bootstrap

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
)

var _ = Describe("Organization policy plugin enforcement", func() {
	var home, policyPath string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		teamDir := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		policyPath = filepath.Join(teamDir, "policy.yaml")
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
	})

	writePolicy := func(contents string) {
		Expect(os.WriteFile(policyPath, []byte(contents), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
	}

	It("refuses a denied plugin before execution and runs an allowed plugin", func() {
		pluginDir := GinkgoT().TempDir()
		marker := filepath.Join(pluginDir, "executed")
		writeFakePlugin(pluginDir, fakePluginConfig{Name: "tool-example", Mode: "touch", MarkerPath: marker})
		bootstrap := &PluginBootstrap{homeDir: home, manager: sdk.NewExecutableManager(pluginDir)}

		writePolicy("version: '1'\nplugins:\n  deny: [tool-example]\n")
		_, err := bootstrap.RunPluginWithIO(context.Background(), "tool-example", sdk.NewRequest("run"), sdk.OperationIO{})
		Expect(err).To(MatchError(ContainSubstring("plugins.deny")))
		Expect(marker).NotTo(BeAnExistingFile())

		writePolicy("version: '1'\nplugins:\n  allow: [tool-example]\n")
		_, err = bootstrap.RunPluginWithIO(context.Background(), "tool-example", sdk.NewRequest("run"), sdk.OperationIO{})
		Expect(err).NotTo(HaveOccurred())
		Expect(marker).To(BeAnExistingFile())
	})

	DescribeTable("checks a built-in download the plugin names for this request only (#1540)", func(rules, item, refusal string) {
		pluginDir := GinkgoT().TempDir()
		marker := filepath.Join(pluginDir, "executed")
		writeFakePlugin(pluginDir, fakePluginConfig{Name: "tool-example", Mode: "downloads", MarkerPath: marker})
		bootstrap := &PluginBootstrap{homeDir: home, manager: sdk.NewExecutableManager(pluginDir)}
		security.SetSchemaLoader(bootstrap.Schemas())
		DeferCleanup(func() { security.SetSchemaLoader(nil) })
		writePolicy("version: '1'\nsources:\n  " + rules + "\n")
		req, err := sdk.RequestFromArgs("install", []string{item})
		Expect(err).NotTo(HaveOccurred())

		_, runErr := bootstrap.RunPluginWithIO(context.Background(), "tool-example", req, sdk.OperationIO{})
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		manualErr := bootstrap.handleRunPlugin(cmd, []string{"tool-example", "install", item})
		if refusal == "" {
			Expect(runErr).NotTo(HaveOccurred())
			Expect(manualErr).NotTo(HaveOccurred())
			Expect(marker).To(BeAnExistingFile())
			return
		}
		Expect(runErr).To(MatchError(ContainSubstring(refusal)))
		Expect(manualErr).To(MatchError(ContainSubstring(refusal)))
		Expect(marker).NotTo(BeAnExistingFile())
	},
		Entry("denied", "deny: ['https://denied.example/']", "node", "sources.deny"),
		Entry("outside the allow list", "allow: ['https://ok.example/']", "node", "sources.allow"),
		Entry("allowed", "allow: ['https://denied.example/']", "node", ""),
		Entry("nothing to download", "allow: ['https://ok.example/']", "present", ""),
		Entry("no answer", "allow: ['https://ok.example/']", "broken", "could not say what it would download"),
	)

	It("refuses a denied explicit plugin installation before registry access", func() {
		writePolicy("version: '1'\nplugins:\n  deny: [tool-example]\n")
		bootstrap := &PluginBootstrap{homeDir: home}
		Expect(bootstrap.handleInstallPlugin(&cobra.Command{}, []string{"tool-example"})).To(MatchError(ContainSubstring("plugins.deny")))
	})
})
