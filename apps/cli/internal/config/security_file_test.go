package config_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("The user's security.yaml (#1406)", func() {
	var (
		settings config.CrossPlatformSettings
		userFile string
	)

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
		userFile = filepath.Join(devexpaths.ForHome(home).Config, "security.yaml")
		Expect(os.MkdirAll(settings.GetConfigDir(), 0o750)).To(Succeed())
	})

	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	validate := func(strict bool) config.ValidationResult {
		GinkgoHelper()
		result, err := config.ValidateConfig(context.Background(), settings, strict)
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	It("applies level 0 to hooks and passes validation", func() {
		write(userFile, "level: 0\nwarn_on_overrides: true\n")
		Expect(validate(true).Diagnostics).To(BeEmpty())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		loaded.HomeDir = settings.HomeDir
		validator, err := loaded.GetCommandValidator()
		Expect(err).NotTo(HaveOccurred())
		Expect(validator.ValidateCommandForApp("zzbin --run now", "zz")).To(MatchError(ContainSubstring("strict mode")))
	})

	It("has its keys and values validated", func() {
		write(userFile, "level: 1\nlvl: 0\n")
		Expect(validate(false).Valid).To(BeTrue())
		Expect(validate(true).Diagnostics).To(ConsistOf(And(HaveField("File", userFile), HaveField("Field", "lvl"), HaveField("Severity", config.SeverityError))))

		write(userFile, "level: 9\n")
		Expect(validate(false).Diagnostics).To(ConsistOf(And(HaveField("File", userFile), HaveField("Message", ContainSubstring("invalid security level: 9")))))
	})

	DescribeTable("is an error in another configuration directory",
		func(dir func() string) {
			misplaced := filepath.Join(dir(), "security.yaml")
			write(misplaced, "level: 0\n")

			Expect(validate(false).Diagnostics).To(ContainElement(And(
				HaveField("Severity", config.SeverityError),
				HaveField("File", misplaced),
				HaveField("Message", ContainSubstring("move its settings to "+userFile)),
			)))
			_, err := settings.GetCommandValidator()
			Expect(err).To(MatchError(And(ContainSubstring(misplaced), ContainSubstring(userFile))))
		},
		Entry("the user's", func() string { return settings.GetUserConfigDir() }),
		Entry("the team's", func() string { return settings.GetTeamConfigDir() }),
		Entry("the current profile's", func() string {
			return filepath.Join(settings.GetUserConfigDir(), "environments", settings.GetEnvironment())
		}),
	)

	It("is an error as a security block of another file", func() {
		dotfiles := filepath.Join(settings.GetUserConfigDir(), "dotfiles.yaml")
		write(userFile, "level: 0\n")
		write(dotfiles, "security:\n  level: 2\n")
		Expect(validate(false).Diagnostics).To(ContainElement(And(
			HaveField("Severity", config.SeverityError), HaveField("File", dotfiles), HaveField("Field", "security"),
			HaveField("Message", ContainSubstring(userFile)),
		)))
	})

	It("is not confused with a security category of applications", func() {
		write(filepath.Join(settings.GetUserConfigDir(), "applications.yaml"), "security:\n  - name: vault\n    install:\n      - provider: apt\n        apt:\n          packages: [vault]\n")
		Expect(validate(false).Diagnostics).NotTo(ContainElement(HaveField("Field", "security")))
	})

	It("is only a warning elsewhere when it is DevEx's own unedited copy", func() {
		shipped, err := shipconfig.Files.ReadFile("security.yaml")
		Expect(err).NotTo(HaveOccurred())
		misplaced := filepath.Join(settings.GetUserConfigDir(), "security.yaml")
		write(misplaced, string(shipped))
		Expect(validate(false).Diagnostics).To(ConsistOf(And(HaveField("Severity", config.SeverityWarning), HaveField("File", misplaced))))
		_, err = settings.GetCommandValidator()
		Expect(err).NotTo(HaveOccurred())
	})

	It("may be a link from another directory", func() {
		write(userFile, "level: 0\n")
		link := filepath.Join(settings.GetUserConfigDir(), "security.yaml")
		Expect(os.MkdirAll(filepath.Dir(link), 0o750)).To(Succeed())
		if err := os.Symlink(userFile, link); err != nil {
			Skip("symbolic links are not available: " + err.Error())
		}
		Expect(validate(true).Diagnostics).To(BeEmpty())
	})
})
