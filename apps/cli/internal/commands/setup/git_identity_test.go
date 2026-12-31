package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/spf13/viper"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Keep every spec in this suite independent of the developer's real git config.
var _ = BeforeEach(func() {
	original := readGlobalGitIdentity
	readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) { return gitplugin.Identity{}, nil }
	DeferCleanup(func() { readGlobalGitIdentity = original })
})

var _ = Describe("Existing git identity", func() {
	useIdentity := func(name, email string) {
		readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
			return gitplugin.Identity{Name: name, Email: email}, nil
		}
	}

	advanceFromTheme := func() *SetupModel {
		model := &SetupModel{
			step: StepTheme,
			system: SystemInfo{
				themes:           []string{"Tokyo Night"},
				detectedPlatform: platform.DetectionResult{OS: "linux", DesktopEnv: "gnome"},
			},
			repo:     mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{},
		}
		updated, _ := model.nextStep()
		return updated
	}

	It("opens the Git step for a vcs-host's SSH key only on Linux", func() {
		useIdentity("Jane Doe", "jane@example.com")
		for goos, want := range map[string]int{"linux": StepGitConfig, "darwin": StepConfirmation, "windows": StepConfirmation} {
			model := &SetupModel{
				step:     StepTheme,
				system:   SystemInfo{themes: []string{"Tokyo Night"}, detectedPlatform: platform.DetectionResult{OS: goos}},
				repo:     mocks.NewMockRepository(),
				settings: config.CrossPlatformSettings{},
			}
			model.selections.stack.Roles = map[string]string{"vcs-host": "github"}
			updated, _ := model.nextStep()
			Expect(updated.step).To(Equal(want), goos)
		}
	})

	It("skips the Git step when a global name and email exist", func() {
		useIdentity("Jane Doe", "jane@example.com")

		model := advanceFromTheme()

		Expect(model.step).To(Equal(StepConfirmation))
		Expect(model.git.gitFullName).To(Equal("Jane Doe"))
		Expect(model.git.gitEmail).To(Equal("jane@example.com"))
		Expect(model.gitIdentityUnchanged()).To(BeTrue())
		Expect(model.View().Content).To(ContainSubstring("Jane Doe <jane@example.com> (existing, unchanged)"))
	})

	It("shows the Git step pre-filled when only one value exists", func() {
		useIdentity("Jane Doe", "")

		model := advanceFromTheme()

		Expect(model.step).To(Equal(StepGitConfig))
		Expect(model.git.gitFullName).To(Equal("Jane Doe"))
		Expect(model.git.gitEmail).To(BeEmpty())
	})

	It("shows the Git step when the existing email is invalid", func() {
		useIdentity("Jane Doe", "not-an-email")

		Expect(advanceFromTheme().step).To(Equal(StepGitConfig))
	})

	It("shows the empty Git step when git has no identity or is missing", func() {
		model := advanceFromTheme()

		Expect(model.step).To(Equal(StepGitConfig))
		Expect(model.git.gitFullName).To(BeEmpty())
		Expect(model.git.gitEmail).To(BeEmpty())
	})

	It("opens the pre-filled Git step when going back from Confirmation", func() {
		useIdentity("Jane Doe", "jane@example.com")
		model := advanceFromTheme()

		model, _ = model.prevStep()

		Expect(model.step).To(Equal(StepGitConfig))
		Expect(model.git.gitFullName).To(Equal("Jane Doe"))
	})

	It("treats an edited identity as a change to apply", func() {
		useIdentity("Jane Doe", "jane@example.com")
		model := advanceFromTheme()

		model.git.gitEmail = "jane@work.example"

		Expect(model.gitIdentityUnchanged()).To(BeFalse())
		Expect(model.View().Content).NotTo(ContainSubstring("(existing, unchanged)"))
	})

	It("does not read git config more than once", func() {
		calls := 0
		readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
			calls++
			return gitplugin.Identity{}, nil
		}
		model := advanceFromTheme()
		model.step = StepTheme
		_, _ = model.nextStep()

		Expect(calls).To(Equal(1))
	})
})

var _ = Describe("Automated git identity", func() {
	BeforeEach(func() { viper.Reset(); DeferCleanup(viper.Reset) })
	DescribeTable("fills only missing global identity fields",
		func(existingName, existingEmail, expectedName, expectedEmail string) {
			readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
				return gitplugin.Identity{Name: existingName, Email: existingEmail}, nil
			}
			viper.Set("setup.git.name", "Setup User")
			viper.Set("setup.git.email", "setup@example.com")
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), config.CrossPlatformSettings{})
			Expect(err).NotTo(HaveOccurred())
			model.loadAutomatedGitIdentity(context.Background())
			Expect(model.git.gitFullName).To(Equal(expectedName))
			Expect(model.git.gitEmail).To(Equal(expectedEmail))
		},
		Entry("new identity", "", "", "Setup User", "setup@example.com"),
		Entry("complete identity", "Existing User", "existing@example.com", "Existing User", "existing@example.com"),
		Entry("name only", "Existing User", "", "Existing User", "setup@example.com"),
		Entry("email only", "", "existing@example.com", "Setup User", "existing@example.com"),
	)
	It("uses system identity defaults after existing values and automated inputs", func(ctx SpecContext) {
		model := SetupModel{}
		model.settings.Dotfiles.Git = []types.GitConfig{{Name: "Default", Email: "default@example.com"}}
		viper.Set("setup.git.name", "Requested")
		model.loadAutomatedGitIdentity(ctx)
		Expect(model.git.gitFullName).To(Equal("Requested"))
		Expect(model.git.gitEmail).To(Equal("default@example.com"))
	})
	It("does not invent an identity when no inputs are supplied", func() {
		model, err := createAutomatedSetupModel(mocks.NewMockRepository(), config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		model.loadAutomatedGitIdentity(context.Background())
		Expect(model.git.gitFullName).To(BeEmpty())
		Expect(model.git.gitEmail).To(BeEmpty())
	})
	It("reports configuration failures in the summary and returns an error", func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_DATA_DIR", dataDir)
		viper.Set("offline", true)
		viper.Set("setup.git.name", "Setup User")
		Expect(os.MkdirAll(filepath.Join(dataDir, "plugins"), 0750)).To(Succeed())
		err := RunAutomatedApplicationList(context.Background(), mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil, installNothing)
		Expect(err).To(MatchError(ContainSubstring("setup completed with 1 errors:")))
		Expect(err).To(MatchError(ContainSubstring("Git configuration:")))
		Expect(err).To(MatchError(ContainSubstring("plugin tool-git is not installed")))
	})
	It("keeps an existing complete identity without requiring a plugin", func() {
		readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
			return gitplugin.Identity{Name: "Existing User", Email: "existing@example.com"}, nil
		}
		viper.Set("setup.git.name", "Replacement User")
		viper.Set("setup.git.email", "replacement@example.com")
		Expect(RunAutomatedApplicationList(context.Background(), nil, config.CrossPlatformSettings{}, nil, installNothing)).To(Succeed())
	})
})

var _ = Describe("Git identity changes", func() {
	It("records only the plugin's successful writes when a later key fails", func(ctx SpecContext) {
		model := SetupModel{}
		run := configurationExecutorFunc(func(_ context.Context, plugin string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
			Expect(plugin).To(Equal("tool-git"))
			Expect(req.Command).To(Equal("identity"))
			Expect(req.Items).To(HaveLen(1))
			Expect(req.Items[0]).To(MatchJSON(`{"id":"set","packages":["set"]}`))
			Expect(req.Settings).To(MatchJSON(`{"name":"New","email":"user@example.com"}`))
			data := json.RawMessage(`{"changes":["Global Git user.name set"],"undo":[{"kind":"git-config","key":"user.name","value":"Old"},{"kind":"created-file","path":"/unrelated"}]}`)
			return sdk.Response{Results: []sdk.Result{{Status: sdk.StatusFailed, Error: "cannot set email", Data: data}}}, errors.New("cannot set email")
		})
		err := model.applyGitConfiguration(ctx, run, "New", "user@example.com")
		Expect(err).To(MatchError(ContainSubstring("cannot set email")))
		Expect(model.systemUndo.changes).To(Equal([]setupundo.Change{{Kind: setupundo.KindGitConfig, Key: "user.name", Value: "Old"}}))
		Expect(model.installation.getChanges()).To(Equal([]string{"Global Git user.name set"}))
	})
})
