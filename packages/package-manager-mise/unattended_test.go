package main_test

import (
	"context"
	"os"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended mise execution", func() {
	It("completes install, uninstall, and upgrade with exact argv and closed stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMisePlugin()
		GinkgoT().Setenv("MISE_LOCAL", "0")

		nodeItem := main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeItem))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, nodeItem))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Build())
		Expect(err).To(Succeed())

		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "--global", "node@22"}},
			{Args: globalPinsArgs()},
			{Args: []string{"unuse", "--yes", "--global", "node"}},
			{Args: []string{"upgrade"}},
		}))
	})

	It("batches multiple core tools into a single mise use call", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "0")
		plugin := main.NewMisePlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall,
			main.MiseItem{ID: "kubectl", Tools: []main.MiseToolSpec{{Tool: "kubectl", Version: "1.37"}}},
			main.MiseItem{ID: "helm", Tools: []main.MiseToolSpec{{Tool: "helm", Version: "4"}}},
		))
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"use", "--global", "kubectl@1.37", "helm@4"}},
		}))
	})

	It("writes the local mise config when MISE_LOCAL is set", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mise", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("MISE_LOCAL", "1")
		plugin := main.NewMisePlugin()

		nodeItem := main.MiseItem{ID: "Node.js", Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}}}
		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, nodeItem))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandUninstall, nodeItem))
		Expect(err).To(Succeed())
		wd, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		// With no project config and no project pin, install writes the working
		// directory's config and uninstall touches nothing (#907).
		Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{
			{Args: []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}},
			{Args: []string{"config", "ls", "--json"}},
			{Args: []string{"use", "--path", wd, "node@22"}},
			{Args: []string{"-C", main.OutsideProjectDir(), "config", "ls", "--json"}},
			{Args: []string{"config", "ls", "--json"}},
		}))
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

		_, err := sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
			ID:    "Codex",
			Tools: []main.MiseToolSpec{{Tool: "codex", Version: "latest"}},
		}))
		Expect(err).To(MatchError(ContainSubstring("mise was installed but is not on PATH")))
		Expect(recorder.Calls("which")).To(Equal([]sdktest.Call{{Args: []string{"mise"}}}))
	})

	It("finds mise in ~/.local/bin for the steps after ensure-installed", func() {
		testhost.SkipOnWindows(GinkgoT(), "this covers the POSIX install path, which runs sh")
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
		_, err = sdktest.RunProvider(context.Background(), plugin, miseItemReq(sdk.CommandInstall, main.MiseItem{
			ID:    "Codex",
			Tools: []main.MiseToolSpec{{Tool: "codex", Version: "latest"}},
		}))
		Expect(err).To(MatchError(ContainSubstring(`executable "mise"`)))
		Expect(os.Getenv("PATH")).To(HavePrefix(userBin + string(os.PathListSeparator)))
	})
})
