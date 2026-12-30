package main_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

func miseItemReq(cmd string, items ...main.MiseItem) sdk.Request {
	b := sdktest.NewRequest(cmd)
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

var _ = Describe("describe ensure-installed and install", func() {
	var (
		plugin   *main.MisePlugin
		recorder *sdktest.Recorder
		bashrc   string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "which", "sh", "curl")
		plugin = main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(true))
		bash := filepath.Join(GinkgoT().TempDir(), "bash")
		Expect(os.WriteFile(bash, []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("SHELL", bash)
		GinkgoT().Setenv("MISE_INSTALL_PATH", "")
		bashrc = filepath.Join(os.Getenv("HOME"), ".bashrc")
	})

	It("lists the verified download, the installer and the rc change without making them", func() {
		recorder.Script("which", []string{"mise"}, sdktest.Response{ExitCode: 1})

		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Validate()).To(Succeed())
		Expect(description.AlreadySatisfied).To(BeFalse())
		Expect(description.Downloads).To(Equal([]sdk.PlannedDownload{{URL: sdk.MiseInstallScriptURL, Verification: sdk.MiseInstallVerification()}}))
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionShell, Target: "sh <verified mise installer>", Scope: sdk.ScopeUser, Detail: "installs mise to ~/.local/bin/mise"},
			{Kind: sdk.ActionFile, Target: bashrc, Scope: sdk.ScopeUser, Detail: "append mise activation"},
		}))

		Expect(recorder.Calls("which")).To(HaveLen(1))
		Expect(recorder.Calls("sh")).To(BeEmpty())
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(bashrc).NotTo(BeAnExistingFile())
	})

	It("omits shell activation when shell_activation is false", func() {
		recorder.Script("which", []string{"mise"}, sdktest.Response{ExitCode: 1})
		disabled := false
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Settings(main.MiseSettings{ShellActivation: &disabled}).
			Build()

		description, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionShell, Target: "sh <verified mise installer>", Scope: sdk.ScopeUser, Detail: "installs mise to ~/.local/bin/mise"},
		}))
	})

	It("shows the MISE_INSTALL_PATH destination the installer will use", func() {
		recorder.Script("which", []string{"mise"}, sdktest.Response{ExitCode: 1})
		GinkgoT().Setenv("MISE_INSTALL_PATH", "/opt/tools/mise")

		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions[0].Detail).To(Equal("installs mise to /opt/tools/mise"))
	})

	It("lists only the rc change when mise is installed but not activated", func() {
		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Downloads).To(BeEmpty())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionFile, Target: bashrc, Scope: sdk.ScopeUser, Detail: "append mise activation"},
		}))
		Expect(bashrc).NotTo(BeAnExistingFile())
	})

	It("is already satisfied when mise is installed and activated", func() {
		Expect(os.WriteFile(bashrc, []byte("eval \"$(mise activate bash)\"\n"), 0o644)).To(Succeed())

		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
		Expect(description.Actions).To(BeEmpty())
	})

	It("notes an unsupported shell instead of failing", func() {
		testhost.SkipOnWindows(GinkgoT(), "this covers the POSIX install path, which runs sh")
		tcsh := filepath.Join(GinkgoT().TempDir(), "tcsh")
		Expect(os.WriteFile(tcsh, []byte("#!/bin/sh\nexit 0\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("SHELL", tcsh)

		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
		Expect(description.Notes).To(ConsistOf(ContainSubstring("unsupported shell: tcsh")))
	})

	It("describes install with runtime_deps and batched mise use", func() {
		DeferCleanup(main.SetTargetOS("linux"))
		DeferCleanup(main.SetLibrarySearchDirs([]string{GinkgoT().TempDir()}))
		DeferCleanup(main.SetLdconfigPaths(nil))
		sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")
		GinkgoT().Setenv("MISE_LOCAL", "0")

		req := miseItemReq(sdk.CommandInstall,
			main.MiseItem{
				ID:    "Node.js",
				Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}},
				RuntimeDeps: []main.MiseRuntimeDep{{
					Library:  "libatomic.so.1",
					OS:       "linux",
					Packages: map[string]string{"apt": "libatomic1"},
				}},
			},
			main.MiseItem{
				ID:    "Go",
				Tools: []main.MiseToolSpec{{Tool: "go", Version: "latest"}},
			},
		)

		description, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Target: "libatomic1", Scope: sdk.ScopeSystem, Detail: "install native runtime dependency libatomic.so.1 with apt-get"},
			{Kind: sdk.ActionPackage, Target: "node@lts go@latest", Scope: sdk.ScopeUser, Detail: "mise use --global"},
		}))
	})

	DescribeTable("downloads mise for a tool only when mise is missing (#1540)", func(command string) {
		recorder.Script("which", []string{"mise"}, sdktest.Response{ExitCode: 1})
		node := main.MiseItem{ID: "node", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}
		use := sdk.PlannedAction{Kind: sdk.ActionPackage, Target: "node@22", Scope: sdk.ScopeUser, Detail: "mise use --global"}

		description, err := sdktest.DescribeProvider(context.Background(), plugin, miseItemReq(command, node))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Downloads).To(Equal([]sdk.PlannedDownload{{URL: sdk.MiseInstallScriptURL, Verification: sdk.MiseInstallVerification()}}))
		Expect(description.Actions).To(ContainElement(use))

		recorder = sdktest.NewRecorder(GinkgoT(), "which", "mise")
		recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml")})
		recorder.Script("mise", globalInstalledArgs(), sdktest.Response{Stdout: `{}`})
		description, err = sdktest.DescribeProvider(context.Background(), plugin, miseItemReq(command, node))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Downloads).To(BeEmpty())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{use}))
	},
		Entry("install", sdk.CommandInstall),
		Entry("ensure-installed", sdk.CommandEnsureInstalled),
	)

	It("describes only the tools ensure-installed is missing", func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "which", "mise")
		recorder.Script("mise", globalPinsArgs(), sdktest.Response{Stdout: configWithTools("config.toml", "node")})
		recorder.Script("mise", globalInstalledArgs(), sdktest.Response{
			Stdout: `{"node":[{"version":"22.1.0","installed":true,"sources":[{"path":"config.toml","requested_version":"22"}]}]}`,
		})
		node := main.MiseItem{ID: "node", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}
		python := main.MiseItem{ID: "python", Tools: []main.MiseToolSpec{{Tool: "python", Version: "3.12"}}}

		description, err := sdktest.DescribeProvider(context.Background(), plugin, miseItemReq(sdk.CommandEnsureInstalled, node, python))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{{Kind: sdk.ActionPackage, Target: "python@3.12", Scope: sdk.ScopeUser, Detail: "mise use --global"}}))
		description, err = sdktest.DescribeProvider(context.Background(), plugin, miseItemReq(sdk.CommandEnsureInstalled, node))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
	})

	It("does not describe unsupported commands", func() {
		_, err := sdktest.DescribeProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, main.MiseItem{
			ID:    "Node.js",
			Tools: []main.MiseToolSpec{{Tool: "node", Version: "lts"}},
		}))
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
		Expect(recorder.Calls("which")).To(BeEmpty())
	})
})
