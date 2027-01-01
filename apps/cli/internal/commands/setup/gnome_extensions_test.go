package setup

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/charmbracelet/x/ansi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("GNOME extensions in the configuration", func() {
	const caffeine = "Caffeine (caffeine@patapon.info)"
	gnome := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DesktopEnv: "gnome"}
	var (
		home     string
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
		GinkgoT().Setenv("XDG_DATA_DIRS", filepath.Join(home, "shared"))
		settings = config.CrossPlatformSettings{HomeDir: home}
		settings.DesktopEnvironments.GNOME.Extensions = []types.GnomeExtension{
			{ID: "caffeine@patapon.info", Name: "Caffeine"},
			{ID: "tactile@lundal.io"},
		}
	})

	model := func(detected platform.DetectionResult) *SetupModel {
		return &SetupModel{step: StepComplete, settings: settings, system: SystemInfo{shells: []string{"bash"}, detectedPlatform: detected}}
	}
	install := func(dataDir, id string) {
		dir := filepath.Join(home, dataDir, "gnome-shell", "extensions", id)
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "metadata.json"), []byte("{}"), 0o600)).To(Succeed())
	}

	It("names them as left to do, with the install command, when setup ends", func() {
		m := model(gnome)
		for _, summary := range []string{ansi.Strip(m.CompletionReport()), captureAutomatedCompletion(m)} {
			Expect(summary).To(ContainSubstring("GNOME extensions left to install"))
			Expect(summary).To(ContainSubstring("• " + caffeine + "\n• tactile@lundal.io\n"))
			Expect(summary).To(ContainSubstring("devex plugin run desktop-gnome install-extensions --extensions=extensions.json --expected-plan="))
		}
	})

	It("names them when setup ends with errors", func() {
		m := model(gnome)
		m.installation.addError("git: failed")
		Expect(ansi.Strip(m.CompletionReport())).To(ContainSubstring(caffeine))
		Expect(captureAutomatedCompletion(m)).To(ContainSubstring(caffeine))
	})

	It("says in the plan that setup leaves them out", func() {
		Expect(ansi.Strip(model(gnome).renderInstallPlan())).To(ContainSubstring(
			"GNOME extensions: not installed by setup, which ends with the commands for " + caffeine + ", tactile@lundal.io\n"))
	})

	It("names them when a custom workflow ends", func() {
		m := NewDynamicSetupModel(&types.SetupConfig{Steps: []types.SetupStep{{ID: "done", Title: "Done", Type: types.StepTypeInfo, Info: &types.InfoContent{Message: "Done"}}}}, nil, settings, gnome, nil)
		Expect(m.CompletionReport()).To(BeEmpty())
		Expect(m.executor.NextStep()).To(Succeed())
		Expect(m.CompletionReport()).To(ContainSubstring(caffeine))
	})

	It("names them for an applications list, in a dry run as well", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("GNOME is detected on Linux only")
		}
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
		DeferCleanup(viper.Reset)
		run := func(dryRun bool) string {
			viper.Set("dry-run", dryRun)
			return captureStdout(func() {
				Expect(RunAutomatedApplicationList(ctx, mocks.NewMockRepository(), settings, nil,
					func(context.Context, []types.CrossPlatformApp) error { return nil })).To(Succeed())
			})
		}
		Expect(run(true)).To(ContainSubstring("GNOME extensions: not installed by setup"))
		Expect(run(false)).To(ContainSubstring("GNOME extensions left to install"))
	})

	DescribeTable("says nothing on other desktops", func(detected platform.DetectionResult) {
		Expect(model(detected).CompletionReport()).NotTo(ContainSubstring("extension"))
		Expect(model(detected).renderInstallPlan()).NotTo(ContainSubstring("extension"))
	},
		Entry("KDE", platform.DetectionResult{OS: "linux", DesktopEnv: "kde"}),
		Entry("no desktop", platform.DetectionResult{OS: "linux", DesktopEnv: "none"}),
		Entry("macOS", platform.DetectionResult{OS: "darwin"}),
	)

	It("leaves out the ones that are already installed", func() {
		install("data", "caffeine@patapon.info")
		Expect(model(gnome).renderGnomeExtensionsLeft()).To(SatisfyAll(
			ContainSubstring("tactile@lundal.io"), Not(ContainSubstring("caffeine"))))

		install("shared", "tactile@lundal.io")
		Expect(model(gnome).renderGnomeExtensionsLeft()).To(BeEmpty())
	})

	It("looks in the folders of the user behind sudo, not root's", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no sudo")
		}
		root := filepath.Join(home, "root")
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: true,
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: root}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: filepath.Join(home, "alice")}, nil
				},
				Getenv: func(key string) string { return map[string]string{"SUDO_USER": "alice"}[key] },
			}
		}
		GinkgoT().Setenv("HOME", root)
		install("alice/.local/share", "caffeine@patapon.info")
		install("root/.local/share", "tactile@lundal.io")
		// Some systems set it to root's default when sudo starts.
		for _, dataHome := range []string{"", filepath.Join(root, ".local", "share")} {
			GinkgoT().Setenv("XDG_DATA_HOME", dataHome)
			Expect(model(gnome).renderGnomeExtensionsLeft()).To(SatisfyAll(
				ContainSubstring("tactile@lundal.io"), Not(ContainSubstring("caffeine"))))
		}
	})

	It("keeps an ID or a name that the plugin refuses out of the commands", func() {
		settings.DesktopEnvironments.GNOME.Extensions = []types.GnomeExtension{
			{ID: "bad id\x1b[2J", Name: "Bad"}, {ID: "tactile@lundal.io", Name: "Tac\ntile"},
		}
		left := model(gnome).renderGnomeExtensionsLeft()
		Expect(left).To(ContainSubstring(`• Bad ("bad id\x1b[2J") — not a valid extension ID`))
		Expect(left).To(ContainSubstring("• tactile@lundal.io\n"))
		Expect(left).To(ContainSubstring(`'[{"uuid":"tactile@lundal.io"}]'`))

		settings.DesktopEnvironments.GNOME.Extensions = settings.DesktopEnvironments.GNOME.Extensions[:1]
		Expect(model(gnome).renderGnomeExtensionsLeft()).NotTo(ContainSubstring("devex plugin run"))
	})

	It("prints commands that a shell runs as they are", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("requires a POSIX shell")
		}
		settings.DesktopEnvironments.GNOME.Extensions = []types.GnomeExtension{{ID: "caffeine@patapon.info", Name: `It's 100% "on" \n $(id)`}}
		bin := filepath.Join(home, "bin")
		Expect(os.MkdirAll(bin, 0o750)).To(Succeed())
		for name, script := range map[string]string{
			"gnome-shell": "echo 'GNOME Shell 48.2'",
			// sha256sum isn't on every macOS, and the hash isn't this spec's subject.
			"sha256sum": "cat >/dev/null; echo 'abc123  -'",
			"devex":     `printf '%s\n' "$*" >> calls; case "$*" in *describe*) echo '[["plan"]]';; esac`,
		} {
			Expect(os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700)).To(Succeed()) // #nosec G306 -- the spec runs it
		}
		// The user's own files with these names must stay.
		work := filepath.Join(home, "work")
		Expect(os.MkdirAll(work, 0o750)).To(Succeed())
		for _, name := range []string{"extensions.json", "plan.json"} {
			Expect(os.WriteFile(filepath.Join(work, name), []byte("mine"), 0o600)).To(Succeed())
		}
		temp := filepath.Join(home, "temp")
		Expect(os.MkdirAll(temp, 0o750)).To(Succeed())
		commands := strings.Join(regexp.MustCompile(`(?m)^  .*$`).FindAllString(model(gnome).renderGnomeExtensionsLeft(), -1), "\n")
		cmd := exec.CommandContext(ctx, "sh", "-ec", commands)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "TMPDIR="+temp, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		for _, name := range []string{"extensions.json", "plan.json"} {
			Expect(os.ReadFile(filepath.Join(work, name))).To(BeEquivalentTo("mine"))
		}
		folders, err := filepath.Glob(filepath.Join(temp, "*"))
		Expect(err).NotTo(HaveOccurred())
		Expect(folders).To(HaveLen(1))
		declaration, err := os.ReadFile(filepath.Join(folders[0], "extensions.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(declaration).To(MatchJSON(`{"shell_version":"48.2","extensions":[{"uuid":"caffeine@patapon.info","name":"It's 100% \"on\" \\n $(id)"}]}`))
		calls, err := os.ReadFile(filepath.Join(folders[0], "calls"))
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Split(strings.TrimSpace(string(calls)), "\n")).To(Equal([]string{
			"plugin run desktop-gnome describe install-extensions --extensions=extensions.json",
			"plugin run desktop-gnome install-extensions --extensions=extensions.json --expected-plan=abc123",
		}))
	})
})
