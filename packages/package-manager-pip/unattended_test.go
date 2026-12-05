package main_test

import (
	"context"
	"os"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-pip"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func pipPkgReq(cmd string, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(cmd)
	for _, p := range pkgs {
		b.Item(sdk.PackagesItem{ID: p, Packages: []string{p}})
	}
	return b.Build()
}

var _ = Describe("Unattended pip execution", func() {
	It("completes all mutations with exact argv and closed stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip", "which")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewPipPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, pipPkgReq(sdk.CommandInstall, "requests"))
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, pipPkgReq(sdk.CommandUninstall, "requests"))
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, pipPkgReq("update", "requests"))
		Expect(err).To(Succeed())

		Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
			{Args: []string{"--no-input", "install", "requests"}, ElevationRequested: true},
			{Args: []string{"--no-input", "uninstall", "-y", "requests"}, ElevationRequested: true},
			{Args: []string{"--no-input", "install", "--upgrade", "pip"}, ElevationRequested: true},
			{Args: []string{"--no-input", "install", "--upgrade", "requests"}, ElevationRequested: true},
		}))
	})
})

var _ = Describe("Pip protocol v2", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
	})

	It("exposes v2 manifest metadata and scope privileges", func() {
		info := main.NewPipPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("pip"))
		Expect(info.Roles).To(ContainElement("package-manager"))

		reqUser := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Build()
		Expect(sdk.PluginOperationPrivilege(info, reqUser).Scope).To(Equal(sdk.ScopeUser))

		reqSys := sdktest.NewRequest(sdk.CommandInstall).Build()
		Expect(sdk.PluginOperationPrivilege(info, reqSys).Scope).To(Equal(sdk.ScopeSystem))
	})

	It("refuses unsupported protocol versions", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			APIVersion(1).
			Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).To(HaveOccurred())
	})

	It("serves schema for items and settings", func() {
		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
	})

	It("describes install, uninstall, upgrade, and create-venv", func() {
		p := main.NewPipPlugin()

		desc, err := sdktest.DescribeProvider(context.Background(), p, pipPkgReq(sdk.CommandInstall, "requests", "flask"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Target).To(Equal("requests"))
		Expect(desc.Actions[1].Target).To(Equal("flask"))

		desc, err = sdktest.DescribeProvider(context.Background(), p, sdktest.NewRequest("create-venv").Settings(map[string]any{"name": "myvenv", "user": true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("myvenv"))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
	})

	It("returns planned results on dry-run without invoking pip", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip", "which")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
			Item(sdk.PackagesItem{ID: "flask", Packages: []string{"flask"}}).
			DryRun(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("pip")).To(BeEmpty())
	})

	It("returns per-item installed and not_installed statuses with exit 0 for is-installed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{Stdout: "Name: requests\n"})
		recorder.Script("pip", []string{"show", "missingpkg"}, sdktest.Response{
			Stderr:   "WARNING: Package(s) not found: missingpkg\n",
			ExitCode: 1,
		})

		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandIsInstalled, "requests", "missingpkg"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("requests"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Item).To(Equal("missingpkg"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("honors user scope and upgrade settings on batch install", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip", "which")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
			Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
			Scope("user").
			Settings(map[string]any{"upgrade": true}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "--user", "--upgrade", "requests", "click"}, ElevationRequested: false},
		}))
	})

	It("supports ensure-installed idempotently across a batch", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{Stdout: "Name: requests\n"})
		recorder.Script("pip", []string{"show", "click"}, sdktest.Response{
			Stderr:   "WARNING: Package(s) not found: click\n",
			ExitCode: 1,
		})

		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
			Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
			Scope("user").
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("pip")).To(ContainElement(sdktest.Call{
			Args:               []string{"install", "--user", "click"},
			ElevationRequested: false,
		}))
	})

	It("freezes installed packages to a file", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		recorder.Script("pip", []string{"freeze"}, sdktest.Response{Stdout: "requests==2.32.0\n"})

		tmpDir := GinkgoT().TempDir()
		origWD, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Chdir(tmpDir)).To(Succeed())
		DeferCleanup(func() { _ = os.Chdir(origWD) })

		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), sdktest.NewRequest("freeze").Settings(map[string]any{"file": "reqs.txt"}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))

		data, err := os.ReadFile(filepath.Join(tmpDir, "reqs.txt"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("requests==2.32.0\n"))
	})
})
