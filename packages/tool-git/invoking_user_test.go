package main_test

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	main "github.com/jameswlane/devex/packages/tool-git"
)

// Like sudo, the fake drops the caller's environment before it runs a command.
// It can't change the account, so it marks the command with the user's name.
const fakeSudo = `#!/bin/sh
if [ -n "$SUDO_REFUSES" ]; then echo "sudo: a password is required" >&2; exit 1; fi
while [ "$1" != "--" ]; do
	if [ "$1" = "-u" ]; then account=$2; fi
	shift
done
shift
exec env -i PATH="$PATH" RAN_AS="$account" "$@"
`

type capturingAdapter struct{ plans []sdk.ExecutionPlan }

func (a *capturingAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		return nil
	}
	a.plans = append(a.plans, plan)
	return nil
}

var _ = Describe("Git configuration under sudo", func() {
	var rootHome, aliceHome, gitLog string
	var plugin *main.GitPlugin

	// elevate makes the plugin see the process sudo leaves behind: root, with
	// the invoking account in SUDO_USER, or no account for plain root.
	elevate := func(sudoUser string) {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		GinkgoT().Setenv("SUDO_USER", sudoUser)
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    true,
				CurrentUser: func() (*user.User, error) { return root, nil },
				LookupUser: func(name string) (*user.User, error) {
					switch name {
					case "alice":
						return alice, nil
					case "root":
						return root, nil
					}
					return nil, user.UnknownUserError(name)
				},
				Getenv: os.Getenv,
			}
		}
	}
	run := func(req sdk.Request) sdk.Response {
		GinkgoHelper()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		return resp
	}
	identity := func(args ...string) sdk.Request {
		GinkgoHelper()
		req, err := sdk.RequestFromArgs("identity", args)
		Expect(err).NotTo(HaveOccurred())
		return req
	}
	setup := func() sdk.Request {
		return sdktest.NewRequest("setup").Settings(map[string]any{
			"name": "Ada", "email": "ada@example.com", "defaults": true,
			"aliases": map[string]string{"st": "status"}, "settings": map[string]any{"rebase.autoStash": true},
		}).Build()
	}
	// configCalls returns the account and directory of every git config call.
	configCalls := func() []string {
		GinkgoHelper()
		data, err := os.ReadFile(gitLog)
		Expect(err).NotTo(HaveOccurred())
		var calls []string
		for line := range strings.Lines(string(data)) {
			if caller, isConfig := strings.CutSuffix(strings.TrimSpace(line), " config"); isConfig {
				calls = append(calls, caller)
			}
		}
		return calls
	}
	read := func(path string) string {
		GinkgoHelper()
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		realGit, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		rootHome, aliceHome = GinkgoT().TempDir(), GinkgoT().TempDir()
		bin := GinkgoT().TempDir()
		gitLog = filepath.Join(bin, "git.log")
		fakeGit := "#!/bin/sh\necho \"${RAN_AS:-root} $(pwd -P) $1\" >> '" + gitLog + "'\nexec '" + realGit + "' \"$@\"\n"
		Expect(os.WriteFile(filepath.Join(bin, "git"), []byte(fakeGit), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bin, "sudo"), []byte(fakeSudo), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		testhost.SetHome(GinkgoT(), rootHome)
		for _, key := range []string{"XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL"} {
			GinkgoT().Setenv(key, "")
			Expect(os.Unsetenv(key)).To(Succeed())
		}
		plugin = main.NewGitPlugin()
	})

	DescribeTable("sets, reads and undoes everything as the invoking user",
		func(keepHome bool) {
			elevate("alice")
			if keepHome {
				testhost.SetHome(GinkgoT(), aliceHome)
			}
			config := filepath.Join(aliceHome, ".gitconfig")

			run(setup())
			Expect(read(config)).To(And(ContainSubstring("name = Ada"), ContainSubstring("email = ada@example.com"),
				ContainSubstring("st = status"), ContainSubstring("autoStash = true"), ContainSubstring("defaultBranch = main")))

			run(sdktest.NewRequest("aliases").Settings(main.GitSettings{Alias: "co", Command: "checkout"}).Build())
			run(sdktest.NewRequest("config").Settings(main.GitSettings{Name: "Ada L"}).Build())
			Expect(run(identity("get")).Results[0].Data).To(MatchJSON(`{"name":"Ada L","email":"ada@example.com","name_set":true,"email_set":true}`))
			run(sdk.NewRequest("excludes-file"))
			status := sdktest.CaptureStdout(GinkgoT(), func() { run(sdk.NewRequest("status")) })
			Expect(status).To(And(ContainSubstring("User Name: Ada L"), ContainSubstring("init.defaultBranch: main"), ContainSubstring("Aliases: 2 configured")))

			run(identity("set", "--name=Grace"))
			for _, item := range []main.GitItem{
				{ID: "set", Key: "user.name", Unset: true},
				{ID: "set", Key: "alias.st", Installed: "status", Unset: true},
				{ID: "set", Key: "rebase.autoStash", Installed: "true", Unset: true},
			} {
				Expect(run(sdktest.NewRequest("identity").Item(item).Build()).Results[0].Changes).To(HaveLen(1), item.Key)
			}
			Expect(read(config)).NotTo(Or(ContainSubstring("name ="), ContainSubstring("st ="), ContainSubstring("autoStash")))

			// Git exits with an error in a directory the user cannot enter.
			Expect(configCalls()).To(HaveEach("alice /"))
			Expect(filepath.Join(rootHome, ".gitconfig")).NotTo(BeAnExistingFile())
		},
		Entry("with root's HOME", false),
		Entry("with HOME kept", true),
	)

	DescribeTable("keeps root's own configuration for root",
		func(sudoUser string) {
			elevate(sudoUser)
			run(setup())
			Expect(read(filepath.Join(rootHome, ".gitconfig"))).To(ContainSubstring("name = Ada"))
			Expect(configCalls()).To(HaveEach(HavePrefix("root ")))
			Expect(filepath.Join(aliceHome, ".gitconfig")).NotTo(BeAnExistingFile())
		},
		Entry("without SUDO_USER", ""),
		Entry("when root runs sudo", "root"),
	)

	It("writes to the configuration file the user chose", func() {
		elevate("alice")
		chosen := filepath.Join(aliceHome, "chosen")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", chosen)
		run(identity("set", "--name=Ada"))
		Expect(read(chosen)).To(ContainSubstring("name = Ada"))
		Expect(filepath.Join(aliceHome, ".gitconfig")).NotTo(BeAnExistingFile())
	})

	It("follows the user's XDG_CONFIG_HOME but not root's", func() {
		elevate("alice")
		folders := map[string]string{
			filepath.Join(aliceHome, "xdg"):     "Chosen",
			filepath.Join(aliceHome, ".config"): "Default",
			filepath.Join(rootHome, ".config"):  "Root",
		}
		for folder, name := range folders {
			Expect(os.MkdirAll(filepath.Join(folder, "git"), 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(folder, "git", "config"), []byte("[user]\n\tname = "+name+"\n"), 0o600)).To(Succeed())
		}
		for folder, name := range map[string]string{filepath.Join(aliceHome, "xdg"): "Chosen", filepath.Join(rootHome, ".config"): "Default"} {
			GinkgoT().Setenv("XDG_CONFIG_HOME", folder)
			Expect(run(identity("get")).Results[0].Data).To(ContainSubstring(`"name":"` + name + `"`))
		}
	})

	It("doesn't mistake a sudo refusal for an unset key", func() {
		elevate("alice")
		GinkgoT().Setenv("SUDO_REFUSES", "1")
		_, err := sdktest.RunProvider(context.Background(), plugin, identity("get"))
		Expect(err).To(MatchError(ContainSubstring("sudo authorization failed")))
	})

	capturePrivilege := func() *capturingAdapter {
		original := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = original })
		adapter := &capturingAdapter{}
		sdk.DefaultPrivilegeAdapter = adapter
		return adapter
	}

	DescribeTable("generates SSH keys as the invoking user",
		func(scope string) {
			adapter := capturePrivilege()
			elevate("alice")
			sshDir := filepath.Join(aliceHome, ".ssh")
			Expect(os.Mkdir(sshDir, 0o700)).To(Succeed())

			_, _ = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("ssh").
				Scope(scope).
				Settings(main.GitSettings{Mode: "generate", Path: filepath.Join(sshDir, "id_devex"), Apply: true}).Build())

			exe, err := os.Executable()
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(adapter.plans[0].Name).To(Equal(exe))
			Expect(adapter.plans[0].SwitchUser).To(BeTrue())
			Expect(adapter.plans[0].IntendedUser.Username).To(Equal("alice"))
			Expect(os.ReadDir(sshDir)).To(BeEmpty())
		},
		Entry("without scope", ""),
		Entry("with system scope", string(sdk.ScopeSystem)),
	)

	It("previews SSH generation once in process for a dry run under sudo", func() {
		if runtime.GOOS != "linux" {
			Skip("SSH setup supports Linux only")
		}
		adapter := capturePrivilege()
		elevate("alice")
		sshDir := filepath.Join(aliceHome, ".ssh")
		Expect(os.Mkdir(sshDir, 0o700)).To(Succeed())
		keyPath := filepath.Join(sshDir, "id_devex")

		var resp sdk.Response
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp = run(sdktest.NewRequest("ssh").DryRun(true).
				Settings(main.GitSettings{Mode: "generate", Path: keyPath, Apply: true}).Build())
		})

		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[0].Item).To(Equal(keyPath))
		Expect(strings.Count(output, "Create unencrypted Ed25519 private key")).To(Equal(1))
		Expect(strings.Count(output, "Preview only")).To(Equal(1))
		Expect(output).To(ContainSubstring(keyPath))
		Expect(output).NotTo(ContainSubstring(rootHome))
		Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		Expect(adapter.plans).To(BeEmpty())
		Expect(os.ReadDir(sshDir)).To(BeEmpty())
	})

	It("prints an existing SSH public key once in process for a dry run under sudo", func() {
		if runtime.GOOS != "linux" {
			Skip("SSH setup supports Linux only")
		}
		adapter := capturePrivilege()
		elevate("alice")
		sshDir := filepath.Join(aliceHome, ".ssh")
		Expect(os.Mkdir(sshDir, 0o700)).To(Succeed())
		keyPath := filepath.Join(sshDir, "id_devex")
		pubKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQA8CyEwhkM/5SLJr/WKRQWKUxSuXMYxHdL2UfrOeZ5"
		Expect(os.WriteFile(keyPath, []byte("PRIVATE SENTINEL"), 0o600)).To(Succeed())
		Expect(os.WriteFile(keyPath+".pub", []byte(pubKey+" alice@host\n"), 0o600)).To(Succeed())

		var resp sdk.Response
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp = run(sdktest.NewRequest("ssh").DryRun(true).
				Settings(main.GitSettings{Mode: "existing", Path: keyPath}).Build())
		})

		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(resp.Results[0].Item).To(Equal(keyPath))
		Expect(strings.Count(output, pubKey)).To(Equal(1))
		Expect(output).To(ContainSubstring(keyPath))
		Expect(output).NotTo(ContainSubstring(rootHome))
		Expect(output).NotTo(ContainSubstring("PRIVATE SENTINEL"))
		Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		Expect(adapter.plans).To(BeEmpty())
	})

	DescribeTable("keeps SSH in process for root",
		func(sudoUser string) {
			if runtime.GOOS != "linux" {
				Skip("SSH setup supports Linux only")
			}
			adapter := capturePrivilege()
			elevate(sudoUser)
			sshDir := filepath.Join(rootHome, ".ssh")
			Expect(os.Mkdir(sshDir, 0o700)).To(Succeed())
			keyPath := filepath.Join(sshDir, "id_devex")

			var resp sdk.Response
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp = run(sdktest.NewRequest("ssh").
					Settings(main.GitSettings{Mode: "generate", Path: keyPath}).Build())
			})

			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[0].Item).To(Equal(keyPath))
			Expect(strings.Count(output, "Create unencrypted Ed25519 private key")).To(Equal(1))
			Expect(os.Getenv("HOME")).To(Equal(rootHome))
			Expect(adapter.plans).To(BeEmpty())
			Expect(os.ReadDir(sshDir)).To(BeEmpty())
		},
		Entry("without SUDO_USER", ""),
		Entry("when root runs sudo", "root"),
	)
})
