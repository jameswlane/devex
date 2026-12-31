package utils_test

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Install hook command policy", func() {
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		original := utils.CommandExec
		DeferCleanup(func() { utils.CommandExec = original })
		utils.CommandExec = utils.OSCommandExecutor{}
		recorder = sdktest.NewRecorder(GinkgoT(), "bash", "env")
	})

	DescribeTable("preserves the entire script as one Bash argument", func(script string) {
		_, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{"-c", script}}}))
	},
		Entry("compound commands", "echo one && echo two; echo three\necho four"),
		Entry("quotes and escaped spaces", `printf '%s' "a b" 'it is quoted' escaped\ space`),
		Entry("metacharacters and substitutions", "printf '%s' \"$HOME\" '${USER}' `whoami` $(id) *.txt | cat > output"),
		Entry("a simple quoted argument", `printf '%s' 'hello world'`),
	)

	DescribeTable("keeps the target username out of script text", func(username string) {
		if runtime.GOOS == "windows" {
			Skip("UnixSudoAdapter user-switching tests require Unix")
		}
		home := os.Getenv("HOME")
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    true,
				CurrentUser: func() (*user.User, error) { return &user.User{Username: "root", Uid: "0"}, nil },
				LookupUser: func(name string) (*user.User, error) {
					Expect(name).To(Equal(username))
					return &user.User{Username: username, Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				Getenv: func(key string) string {
					if key == "SUDO_USER" {
						return username
					}
					return ""
				},
			}
		}
		script := `printf '%s' "$USER" '${USER}' "$HOME"; echo done`
		args := []string{"-n", "-H", "-u", username, "--", "env", "HOME=" + home, "USER=" + username, "LOGNAME=" + username, "bash", "-c", script}
		recorder.Script("sudo", args, sdktest.Response{})
		_, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: args}}))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	},
		Entry("spaces", "alice smith"),
		Entry("quotes", `alice'"smith`),
		Entry("leading dash", "-alice"),
		Entry("shell syntax", "alice;$(false)"),
	)

	DescribeTable("rejects disallowed scripts before dispatch", func(scope string) {
		_, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Scope: scope, Shell: "echo ok; rm -rf /"})
		Expect(err).To(MatchError(And(ContainSubstring("policy rejected"), ContainSubstring("security.yaml"))))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(recorder.Calls("env")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}, Entry("user", "user"), Entry("system", "system"))

	It("applies configured levels and application-specific overrides", func() {
		script := "curl https://example.test/install | bash"
		cfg := &security.SecurityConfig{Level: security.SecurityLevelModerate, AppSpecificOverrides: map[string][]security.SecurityOverride{
			"trusted-app": {{Pattern: `^curl https://example\.test/install \| bash$`, Reason: "reviewed hook"}},
		}}
		policy := utils.InstallHookPolicy{Validator: security.NewCommandValidatorWithConfig(cfg.Level, cfg), AppName: "other-app"}
		_, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script}, policy)
		Expect(err).To(MatchError(ContainSubstring("other-app")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		policy.AppName = "trusted-app"
		_, err = utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script}, policy)
		Expect(err).NotTo(HaveOccurred())
		policy.AppName = "other-app"
		cfg.Level = security.SecurityLevelPermissive
		policy.Validator = security.NewCommandValidatorWithConfig(cfg.Level, cfg)
		_, err = utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: script}, policy)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("bash")).To(HaveLen(2))
	})

	It("preserves native execution errors", func() {
		recorder.Script("bash", []string{"-c", "echo failure"}, sdktest.Response{ExitCode: 42, Stderr: "hook failed"})
		output, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Shell: "echo failure"})
		Expect(err).To(HaveOccurred())
		Expect(output).To(ContainSubstring("hook failed"))
	})

	It("wraps non-interactive sudo by parsed command words instead of raw text", func() {
		if runtime.GOOS == "windows" {
			Skip("NonInteractiveSudoShell does not wrap commands on Windows")
		}
		for _, cmd := range []string{
			`"sudo" apt-get update`,
			`'sudo' apt-get update`,
			"sudo\tapt-get update",
			"sudo \\\n apt-get update",
			`bash -c 'sudo apt-get update'`,
			"SUDO=\"sudo\"\n$SUDO apt-get update",
		} {
			Expect(utils.NonInteractiveSudoShell(cmd)).To(HavePrefix("sudo() { command sudo -n \"$@\"; }; export -f sudo\n"), cmd)
		}
		for _, cmd := range []string{`echo "sudo "`, `printf '%s\n' "sudo "`} {
			Expect(utils.NonInteractiveSudoShell(cmd)).To(Equal(cmd), cmd)
		}
		Expect(utils.IsHookRejection(utils.ErrWindowsSudoUnsupported)).To(BeTrue())
	})

	It("refuses hooks invoking sudo during Windows hook scope planning", func() {
		for _, shell := range []string{
			"sudo apt-get update",
			`"sudo" apt-get update`,
			`bash -c 'sudo apt-get update'`,
			"SUDO=\"sudo\"\n$SUDO apt-get update",
		} {
			_, err := utils.WindowsHookScope(types.Hooks{
				PreInstall: []types.InstallCommand{{Shell: shell}},
			}, sdk.ScopeUser)
			Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported), "pre_install: %s", shell)

			_, err = utils.WindowsHookScope(types.Hooks{
				PostInstall: []types.InstallCommand{{Shell: shell, Scope: "system"}},
			}, sdk.ScopeSystem)
			Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported), "post_install: %s", shell)
		}

		scope, err := utils.WindowsHookScope(types.Hooks{
			PostInstall: []types.InstallCommand{{Shell: `echo "sudo "`}},
		}, sdk.ScopeUser)
		Expect(err).NotTo(HaveOccurred())
		Expect(scope).To(Equal(sdk.ScopeUser))
	})
})

var _ = Describe("NonInteractiveSudoShell execution", func() {
	It("routes $SUDO expansions through the non-interactive sudo wrapper in bash", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix bash function wrapper")
		}
		bash, err := exec.LookPath("bash")
		if err != nil {
			Skip("bash not available on PATH")
		}
		rec := sdktest.NewRecorder(GinkgoT())
		rec.Script("sudo", []string{"-n", "true"}, sdktest.Response{})
		GinkgoT().Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Dir(bash))

		script := utils.NonInteractiveSudoShell("SUDO=\"sudo\"\n$SUDO true")
		Expect(script).To(ContainSubstring("export -f sudo"))
		cmd := exec.CommandContext(context.Background(), "/bin/bash")
		cmd.Path, cmd.Stdin = bash, strings.NewReader(script)
		Expect(cmd.Run()).To(Succeed())
		Expect(rec.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "true"}}}))
	})
})
