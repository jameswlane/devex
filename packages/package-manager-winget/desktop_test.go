package main_test

import (
	"context"
	"runtime"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func desktopFlags(override string) []string {
	return []string{"--silent", "--accept-source-agreements", "--disable-interactivity", "--override", override}
}

var _ = Describe("winget package changes", func() {
	const id = "DOCKER.DockerDesktop"
	var plugin *main.WingetPlugin
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "winget")
		DeferCleanup(main.SetArchitectureForTesting("amd64"))
		if runtime.GOOS == "windows" {
			prev := sdk.DefaultPrivilegeAdapter
			DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = prev })
			sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return false, nil })
		}
		plugin = main.NewWingetPlugin()
	})
	It("selects each winget source independently, even in a mixed upgrade", func(ctx SpecContext) {
		req := sdktest.NewRequest(sdk.CommandUpgrade).Scope("user").
			Item(sdk.PackagesItem{ID: "Tools", Packages: []string{"XP89DCGQ3K6VLD", "Git.Git"}}).
			Item(sdk.PackagesItem{ID: "Editor", Packages: []string{"Example.Editor"}, Options: map[string]any{"source": "Private Apps"}}).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		calls := recorder.Calls("winget")
		Expect(calls).To(HaveLen(3))
		ids := []string{"XP89DCGQ3K6VLD", "Git.Git", "Example.Editor"}
		for index, source := range []string{"msstore", "winget", "Private Apps"} {
			Expect(calls[index].Args).To(Equal([]string{"upgrade", "--id", ids[index], "--exact", "--source", source,
				"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity", "--scope", "user"}))
		}
	})

	It("uses a configured source once for a Store-shaped ID on install", func(ctx SpecContext) {
		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").
			Item(sdk.PackagesItem{ID: "9NBLGGH4NNS1", Options: map[string]any{"source": "Mirror"}}).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("winget")).To(Equal([]sdktest.Call{{Args: []string{
			"install", "--id", "9NBLGGH4NNS1", "--exact", "--source", "Mirror", "--silent", "--accept-package-agreements",
			"--accept-source-agreements", "--disable-interactivity", "--no-upgrade", "--scope", "user",
		}}}))
	})

	DescribeTable("rejects an invalid source before changing any package", func(ctx SpecContext, source any) {
		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Options: map[string]any{"source": source}}).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("--source")))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	}, Entry("empty", " "), Entry("another flag", "--force"), Entry("multiple", []string{"a", "b"}))

	request := func(command string, flag bool) sdk.Request {
		return sdktest.NewRequest(command).Scope("user").Item(main.WingetItem{PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{id}}, LeaveTerms: flag}).Build()
	}
	DescribeTable("leaves acceptance to the user", func(command string, flag bool) {
		req := request(command, flag)
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		calls := recorder.Calls("winget")
		Expect(calls).To(HaveLen(1))
		override := "install --quiet --no-windows-containers"
		if command == sdk.CommandInstall {
			override = "install --quiet --backend=wsl-2 --no-windows-containers"
		}
		want := append([]string{command, "--id", id, "--exact", "--source", "winget"}, desktopFlags(override)...)
		if command == sdk.CommandInstall {
			want = append(want, "--no-upgrade")
		}
		Expect(calls[0].Args).To(Equal(append(want, "--scope", "user")))
	}, Entry("install", sdk.CommandInstall, false), Entry("structured install", sdk.CommandInstall, true), Entry("upgrade", sdk.CommandUpgrade, false), Entry("structured upgrade", sdk.CommandUpgrade, true))
	It("keeps the app identity in previews and queries and removes it without an install override", func() {
		ctx := context.Background()
		req := request(sdk.CommandInstall, true)
		req.Options.DryRun = true
		resp, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		desc, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions[0].Target).To(Equal(id))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
		Expect(recorder.Calls("winget")).To(BeEmpty())
		for _, command := range []string{sdk.CommandIsInstalled, sdk.CommandUninstall} {
			resp, err = sdktest.RunProvider(ctx, plugin, request(command, true))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Item).To(Equal("Docker"))
		}
		calls := recorder.Calls("winget")
		Expect(calls).To(HaveLen(2))
		Expect(calls[1].Args).NotTo(ContainElement("--override"))
	})
	It("removes nothing when nobody can close Docker's window", func() {
		req := request(sdk.CommandUninstall, true)
		req.Options.Unattended = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("until somebody closes its window")))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})
	withBackend := func(command, backend string, packages ...string) sdk.Request {
		return sdktest.NewRequest(command).Item(main.WingetItem{PackagesItem: sdk.PackagesItem{Packages: packages}, LeaveTerms: true, Backend: backend}).Build()
	}
	It("installs with the chosen backend and keeps the one in use during an upgrade", func() {
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUpgrade} {
			_, err := sdktest.RunProvider(context.Background(), plugin, withBackend(command, "docker-vmm", id))
			Expect(err).NotTo(HaveOccurred())
		}
		calls := recorder.Calls("winget")
		Expect(calls).To(HaveLen(2))
		Expect(calls[0].Args).To(ContainElement("install --quiet --backend=docker-vmm --no-windows-containers"))
		Expect(calls[1].Args).To(ContainElement("install --quiet --no-windows-containers"))
	})
	It("says in the plan which backend it gets", func() {
		for command, detail := range map[string]string{sdk.CommandInstall: "with the docker-vmm backend; for all users, Docker's installer also turns on Hyper-V if this Windows has it", sdk.CommandUpgrade: "keeps the backend it uses"} {
			req := withBackend(command, "docker-vmm", id)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0].Detail).To(HaveSuffix(detail))
		}
		req := request(sdk.CommandInstall, true)
		req.Options.DryRun = true
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Changes[0].Detail).To(HaveKeyWithValue("backend", "wsl-2"))
	})
	It("refuses a backend that Docker replaces with WSL 2 on Arm", func() {
		Expect(main.CheckBackend("arm64", "docker-vmm")).To(MatchError(ContainSubstring("only wsl-2 on Windows for Arm")))
		Expect(main.CheckBackend("arm64", "hyper-v")).NotTo(Succeed())
		Expect(main.CheckBackend("arm64", "wsl-2")).To(Succeed())
		Expect(main.CheckBackend("arm64", "")).To(Succeed())
		Expect(main.CheckBackend("amd64", "docker-vmm")).To(Succeed())
	})
	DescribeTable("refuses a backend before it runs winget", func(req sdk.Request, reason string) {
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring(reason)))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	},
		Entry("that Docker doesn't have", withBackend(sdk.CommandInstall, "podman", id), "backend must be docker-vmm, wsl-2, hyper-v"),
		Entry("for another package", sdktest.NewRequest(sdk.CommandInstall).Item(main.WingetItem{PackagesItem: sdk.PackagesItem{Packages: []string{"Git.Git"}}, Backend: "wsl-2"}).Build(), "backend: only Docker.DockerDesktop has one, not Git.Git"))
	It("rejects an unsupported package before starting a batch", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).Item(main.WingetItem{PackagesItem: sdk.PackagesItem{Packages: []string{id, "Git.Git"}}, LeaveTerms: true}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("leave_terms")))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})
})
