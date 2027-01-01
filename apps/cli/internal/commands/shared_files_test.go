package commands_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	cmdSharedDestName     = ".cli-shared.conf"
	cmdSharedWarning      = "app-a and app-b can both write "
	cmdFlagNonInteractive = "--non-interactive"
	cmdKeyDryRun          = "dry-run"
)

func writeSharedConfigYAML(home, srcA, srcB string) string {
	GinkgoHelper()
	cfgFile := filepath.Join(home, "config.yaml")
	body := fmt.Sprintf(`applications:
  - name: app-a
    install:
      - provider: config
        config_files:
          - source: %s
            destination: ~/%s
  - name: app-b
    install:
      - provider: config
        config_files:
          - source: %s
            destination: %s
`, srcA, cmdSharedDestName, srcB, filepath.Join(home, cmdSharedDestName))
	Expect(os.WriteFile(cfgFile, []byte(body), 0o600)).To(Succeed())
	viper.SetConfigFile(cfgFile)
	Expect(viper.ReadInConfig()).To(Succeed())
	return cfgFile
}

var _ = Describe("CLI shared config_files warnings", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
		srcA     string
		srcB     string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_NONINTERACTIVE", "1")
		settings = config.CrossPlatformSettings{HomeDir: home}
		repo = mocks.NewMockRepository()
		srcA = filepath.Join(home, "src-a.conf")
		srcB = filepath.Join(home, "src-b.conf")
		Expect(os.WriteFile(srcA, []byte("from-a\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(srcB, []byte("from-b\n"), 0o600)).To(Succeed())
		writeSharedConfigYAML(home, srcA, srcB)
	})

	It("prints the shared-destination warning in devex config validate text, JSON, and --strict", func() {
		dest := filepath.Join(home, cmdSharedDestName)

		var textOut bytes.Buffer
		cmd := commands.NewConfigCmdWithPluginProvider(repo, settings, nil)
		cmd.SetOut(&textOut)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"validate", "--strict"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(textOut.String()).To(ContainSubstring(cmdSharedWarning + dest))
		Expect(textOut.String()).To(ContainSubstring("Found 1 warning(s)"))

		var jsonOut bytes.Buffer
		jsonCmd := commands.NewConfigCmdWithPluginProvider(repo, settings, nil)
		jsonCmd.SetOut(&jsonOut)
		jsonCmd.SetErr(GinkgoWriter)
		jsonCmd.SetArgs([]string{"validate", "--strict", "--format", "json"})
		Expect(jsonCmd.Execute()).To(Succeed())

		var parsed agentapi.ValidationResult
		Expect(json.Unmarshal(jsonOut.Bytes(), &parsed)).To(Succeed())
		Expect(parsed.Valid).To(BeTrue())
		Expect(parsed.Warnings).To(Equal(1))
		Expect(parsed.Diagnostics).To(ContainElement(And(
			HaveField("Severity", agentapi.SeverityWarning),
			HaveField("Category", agentapi.CategoryApplicationConflict),
			HaveField("Message", ContainSubstring(cmdSharedWarning+dest)),
		)))
		By("checking devex init --validate reports the same warning")
		var initOut bytes.Buffer
		initCmd := commands.NewInitCmd(repo, settings)
		initCmd.SetOut(&initOut)
		initCmd.SetErr(GinkgoWriter)
		initCmd.SetArgs([]string{"--validate"})
		Expect(initCmd.Execute()).To(Succeed())
		Expect(initOut.String()).To(ContainSubstring(cmdSharedWarning + dest))
	})

	It("prints the shared-destination warning in install --dry-run (text and JSON), real install, and setup --dry-run", func() {
		dest := filepath.Join(home, cmdSharedDestName)

		By("checking install --dry-run text")
		viper.Set(cmdKeyDryRun, true)
		var dryText bytes.Buffer
		dryCmd := commands.NewInstallCmdWithPluginProvider(repo, settings, nil)
		dryCmd.SetOut(&dryText)
		dryCmd.SetErr(GinkgoWriter)
		dryCmd.SetArgs([]string{cmdFlagNonInteractive})
		Expect(dryCmd.Execute()).To(Succeed())
		Expect(dryText.String()).To(ContainSubstring(cmdSharedWarning + dest))
		Expect(dest).NotTo(BeAnExistingFile())

		By("checking install --dry-run --format json produces the same digest twice")
		runDryJSON := func() (warnings []string, digest string) {
			var dryJSON bytes.Buffer
			jsonCmd := commands.NewInstallCmdWithPluginProvider(repo, settings, nil)
			jsonCmd.SetOut(&dryJSON)
			jsonCmd.SetErr(GinkgoWriter)
			jsonCmd.SetArgs([]string{cmdFlagNonInteractive, "--format", "json"})
			Expect(jsonCmd.Execute()).To(Succeed())
			var planPayload struct {
				Warnings []string `json:"warnings"`
				Digest   string   `json:"digest"`
			}
			Expect(json.Unmarshal(dryJSON.Bytes(), &planPayload)).To(Succeed())
			return planPayload.Warnings, planPayload.Digest
		}
		firstWarnings, firstDigest := runDryJSON()
		secondWarnings, secondDigest := runDryJSON()
		Expect(firstWarnings).To(ContainElement(ContainSubstring(cmdSharedWarning + dest)))
		Expect(firstDigest).NotTo(BeEmpty())
		Expect(secondDigest).To(Equal(firstDigest))
		Expect(secondWarnings).To(Equal(firstWarnings))

		By("checking setup --dry-run with an applications list")
		var setupText bytes.Buffer
		setupCmd := commands.NewSetupCmd(repo, settings)
		setupCmd.SetOut(&setupText)
		setupCmd.SetErr(GinkgoWriter)
		setupCmd.SetArgs([]string{cmdFlagNonInteractive})
		Expect(setupCmd.Execute()).To(Succeed())
		Expect(setupText.String()).To(ContainSubstring(cmdSharedWarning + dest))
		Expect(dest).NotTo(BeAnExistingFile())

		By("checking real install output")
		viper.Set(cmdKeyDryRun, false)
		var realOut bytes.Buffer
		realCmd := commands.NewInstallCmdWithPluginProvider(repo, settings, nil)
		realCmd.SetOut(&realOut)
		realCmd.SetErr(GinkgoWriter)
		realCmd.SetArgs([]string{cmdFlagNonInteractive})
		Expect(realCmd.Execute()).To(Succeed())
		Expect(realOut.String()).To(ContainSubstring(cmdSharedWarning + dest))
		content, err := fs.ReadFile(os.DirFS(home), cmdSharedDestName)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("from-b\n"))
	})

	It("warns in install --dry-run when a planned app shares a destination with an already-installed app", func() {
		dest := filepath.Join(home, cmdSharedDestName)
		installedApp := types.CrossPlatformApp{
			Name: "installed-owner",
			Install: []types.InstallOption{{
				Provider:    types.InstallMethodConfig,
				ConfigFiles: []types.ConfigFile{{Source: srcA, Destination: "~/" + cmdSharedDestName}},
			}},
		}
		Expect(repo.AddApp(installedApp.Name)).To(Succeed())
		encoded, err := json.Marshal(installedApp)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:"+installedApp.Name, string(encoded))).To(Succeed())

		viper.Set(cmdKeyDryRun, true)
		var dryText bytes.Buffer
		dryCmd := commands.NewInstallCmdWithPluginProvider(repo, settings, nil)
		dryCmd.SetOut(&dryText)
		dryCmd.SetErr(GinkgoWriter)
		dryCmd.SetArgs([]string{"app-a", cmdFlagNonInteractive})
		Expect(dryCmd.Execute()).To(Succeed())
		Expect(dryText.String()).To(ContainSubstring("app-a and installed-owner can both write " + dest))
	})
})
