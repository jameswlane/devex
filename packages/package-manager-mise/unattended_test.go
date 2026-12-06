package main_test

import (
	"context"
	"os"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended mise execution", func() {
	It("completes all mutations with exact argv and closed stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMisePlugin()
		GinkgoT().Setenv("MISE_LOCAL", "0")

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "node@22"))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "node@22"))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Build())
		Expect(err).To(Succeed())

		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "--global", "node@22"}},
			{Args: []string{"unuse", "--global", "node@22"}},
			{Args: []string{"prune", "--yes", "node"}},
			{Args: []string{"plugins", "update"}},
			{Args: []string{"upgrade"}},
		}))
	})

	It("upgrades specific tools within their version prefix without updating plugins", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUpgrade, "node@24", "java@21"))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"upgrade", "node@24", "java@21"}},
		}))
	})

	It("downloads several tools, then activates them in one mise use", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "kubectl@1.31", "helm@3"))
		Expect(err).To(Succeed())
		calls := recorder.Calls("mise")
		Expect(calls).To(HaveLen(3))
		Expect(calls[:2]).To(ConsistOf(
			sdktest.Call{Args: []string{"install", "kubectl@1.31"}},
			sdktest.Call{Args: []string{"install", "helm@3"}},
		))
		Expect(calls[2]).To(Equal(sdktest.Call{Args: []string{"use", "--global", "kubectl@1.31", "helm@3"}}))
	})

	It("installs backend tools together with their install dependencies in one mise use", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "uv@latest", "pipx:aider-chat[python=3.12]@latest"))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "--global", "uv@latest", "pipx:aider-chat[python=3.12]@latest"}},
		}))
	})

	It("writes the local mise config when MISE_LOCAL is set", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "1")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "node@22"))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "node@22"))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "node@22"}},
			{Args: []string{"unuse", "node@22"}},
			{Args: []string{"prune", "--yes", "node"}},
		}))
	})

	It("prunes removed tools so their shims leave PATH, keeping npm scopes", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "npm:@google/gemini-cli", "pipx:aider-chat"))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"unuse", "--global", "npm:@google/gemini-cli", "pipx:aider-chat"}},
			{Args: []string{"prune", "--yes", "npm:@google/gemini-cli", "pipx:aider-chat"}},
		}))
	})

	It("fails removal when prune fails, so DevEx keeps its record and can retry", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		recorder.Script("mise", []string{"prune", "--yes", "pipx:aider-chat"}, sdktest.Response{ExitCode: 1})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandUninstall, "pipx:aider-chat"))
		Expect(err).To(MatchError(ContainSubstring("failed to prune removed tools pipx:aider-chat")))
	})

	It("runs ensure-installed when mise is not on PATH yet", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("which")).To(Equal([]sdktest.Call{{Args: []string{"mise"}}}))
	})

	It("sets mise up before install when mise is not on PATH yet", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "codex@latest"))
		Expect(err).To(MatchError(ContainSubstring("mise was installed but is not on PATH")))
		Expect(recorder.Calls("which")).To(Equal([]sdktest.Call{{Args: []string{"mise"}}}))
	})

	It("finds mise in ~/.local/bin for the steps after ensure-installed", func() {
		sdktest.NewRecorder(GinkgoT(), "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		home, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		userBin := filepath.Join(home, ".local", "bin")
		Expect(os.MkdirAll(userBin, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(userBin, "mise"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		plugin := main.NewMisePlugin()
		_, err = sdktest.RunProvider(context.Background(), plugin, miseToolsReq(sdk.CommandInstall, "node@22"))
		Expect(err).To(MatchError(ContainSubstring(`executable "mise"`)))
		Expect(os.Getenv("PATH")).To(HavePrefix(userBin + string(os.PathListSeparator)))
	})
})
