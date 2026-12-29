package commands

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// writeUserTemplate saves a template in home's own templates folder.
func writeUserTemplate(home, file, content string) {
	GinkgoHelper()
	path := filepath.Join(devexpaths.ForHome(home).Config, "templates", file)
	Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
}

var _ = Describe("The user's own templates under sudo (#1432)", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		rootHome := GinkgoT().TempDir()
		original := sdk.NewPrivilegeResolver
		resolver := original()
		account, err := resolver.CurrentUser()
		Expect(err).NotTo(HaveOccurred())
		invoking := *account
		invoking.HomeDir = home
		resolver.Elevated = true
		resolver.CurrentUser = func() (*user.User, error) { return &user.User{Username: "root", Uid: "0", HomeDir: rootHome}, nil }
		resolver.LookupUser = func(string) (*user.User, error) { return &invoking, nil }
		resolver.Getenv = func(key string) string {
			if key == "SUDO_USER" {
				return account.Username
			}
			return os.Getenv(key)
		}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		// sudo sets HOME to root's; the XDG and Windows folders follow the home.
		GinkgoT().Setenv("HOME", rootHome)
		GinkgoT().Setenv("USERPROFILE", rootHome)
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA", "DEVEX_CONFIG_DIR"} {
			GinkgoT().Setenv(key, "")
		}
	})

	DescribeTable("finds the template for", func(action templates.LifecycleAction) {
		if os.PathSeparator == '\\' {
			Skip("Windows has no sudo")
		}
		m := newTemplateMachine("mine", "  install:\n    - {id: a, plugin: {name: tool-demo, command: provision, args: [a]}}\n")
		// newTemplateMachine points HOME at its own folder; this one is root's.
		writeUserTemplate(home, "mine.yaml", string(must(os.ReadFile(m.template))))
		m.failOnly("provision a")
		err := executeTemplateInstall(GinkgoT().Context(), "mine", templateInstallOptions{NonInteractive: true}, config.CrossPlatformSettings{}, nil)
		Expect(err).To(MatchError(ContainSubstring("simulated failure")))
		m.failOnly()
		if action == templates.LifecycleInstall {
			Expect(m.resume(m.lastRun(templates.LifecycleInstall).ID, config.CrossPlatformSettings{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"provision a"}))
			return
		}
		err = executeTemplateLifecycle(GinkgoT().Context(), "mine", action, templateLifecycleOptions{NonInteractive: true}, config.CrossPlatformSettings{}, nil)
		Expect(err).To(MatchError(ContainSubstring("no successful install run found for template 'mine'")))
	},
		Entry("devex runs resume", templates.LifecycleInstall),
		Entry("devex maintain", templates.LifecycleMaintain),
		Entry("devex status", templates.LifecycleStatus),
		Entry("devex remove", templates.LifecycleRemove),
	)
})

func must[T any](value T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return value
}

var _ = Describe("A user template with a built-in template's ID (#1451)", func() {
	const own = `schema_version: devex.template/v1
id: backend
name: My Own Backend
version: 9.9.9
description: mine
lifecycle:
  install:
    - {id: g, app: {ref: git}}
`
	var home string

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		home = must(devexHomeDir())
	})

	// run returns what the command prints and its error.
	run := func(cmd *cobra.Command, args ...string) (string, error) {
		GinkgoHelper()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(args)
		file := must(os.CreateTemp(GinkgoT().TempDir(), "stdout"))
		stdout := os.Stdout
		os.Stdout = file
		err := cmd.Execute()
		os.Stdout = stdout
		return string(must(os.ReadFile(file.Name()))), errors.Join(err, file.Close())
	}

	DescribeTable("is what template info shows", func(file string) {
		writeUserTemplate(home, file, own)
		out, err := run(newTemplateInfoCmd(), "backend")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(And(ContainSubstring("Name: My Own Backend"), ContainSubstring("Version: 9.9.9"), Not(ContainSubstring("DevEx Team"))))
	},
		Entry("from a file with another name", "mine.yaml"),
		Entry("from a folder with another name", filepath.Join("mine", "manifest.yaml")),
		Entry("from a folder with the same name", filepath.Join("backend", "manifest.yaml")),
	)

	It("makes template info show why it doesn't load", func() {
		writeUserTemplate(home, "mine.yaml", own+"title: typo\n")
		out, err := run(newTemplateInfoCmd(), "backend")
		Expect(err).To(MatchError(And(ContainSubstring(`failed to load user template "backend"`), ContainSubstring("title"))))
		Expect(out).To(BeEmpty())
	})

	It("leaves the other built-in templates alone", func() {
		writeUserTemplate(home, "mine.yaml", own+"title: typo\n")
		out, err := run(newTemplateInfoCmd(), "full-stack")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Source: builtin"))
	})

	It("is what template list shows, and the first of two is used", func() {
		writeUserTemplate(home, "a.yaml", own)
		writeUserTemplate(home, "b.yaml", `schema_version: devex.template/v1
id: backend
name: Second Backend
version: 1.0.0
description: second
lifecycle:
  install:
    - {id: g, app: {ref: git}}
`)
		out, err := run(newTemplateListCmd(), "--include-user")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(MatchRegexp(`(?m)^backend\s+My Own Backend\s+9\.9\.9\s+user\s`))
		Expect(out).NotTo(Or(ContainSubstring("Backend Development"), ContainSubstring("Second Backend")))
	})
})
