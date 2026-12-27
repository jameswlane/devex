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

	It("exposes v2 manifest metadata and runs as the invoking user", func() {
		info := main.NewPipPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("pip"))
		Expect(info.Roles).To(Equal([]string{"python-packages"}))

		// pip elevates its own system-wide calls; --user installs stay in the
		// invoking user's site-packages.
		for _, scope := range []string{"", "user", "system"} {
			Expect(sdk.PluginOperationPrivilege(info, sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Build())).To(BeNil())
		}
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

	Describe("item options (#1399)", func() {
		BeforeEach(func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("requirements.txt", []byte("requests\n"), 0o600)).To(Succeed())
		})

		DescribeTable("a requirements install and describe use the same scope",
			func(item main.PipItem, settings main.PipSettings, scope string, want []string, described sdk.OperationScope) {
				item.Requirements = "requirements.txt"
				for _, command := range []string{sdk.CommandInstall, sdk.CommandEnsureInstalled} {
					recorder := sdktest.NewRecorder(GinkgoT(), "pip")
					req := sdktest.NewRequest(command).Item(item).Settings(settings).Scope(scope).Build()

					_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
					Expect(err).NotTo(HaveOccurred())
					Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
						{Args: want, ElevationRequested: described == sdk.ScopeSystem},
					}))

					desc, err := sdktest.DescribeProvider(context.Background(), main.NewPipPlugin(), req)
					Expect(err).NotTo(HaveOccurred())
					Expect(desc.Actions).To(HaveLen(1))
					Expect(desc.Actions[0].Scope).To(Equal(described))
				}
			},
			Entry("no user option", main.PipItem{}, main.PipSettings{}, "",
				[]string{"install", "-r", "requirements.txt"}, sdk.ScopeSystem),
			Entry("user item", main.PipItem{User: true}, main.PipSettings{}, "",
				[]string{"install", "--user", "-r", "requirements.txt"}, sdk.ScopeUser),
			Entry("user item with upgrade", main.PipItem{User: true, Upgrade: true}, main.PipSettings{}, "",
				[]string{"install", "--user", "--upgrade", "-r", "requirements.txt"}, sdk.ScopeUser),
			Entry("system setting over a user item", main.PipItem{User: true}, main.PipSettings{System: true}, "",
				[]string{"install", "-r", "requirements.txt"}, sdk.ScopeSystem),
			Entry("system request over a user setting", main.PipItem{}, main.PipSettings{User: true}, "system",
				[]string{"install", "-r", "requirements.txt"}, sdk.ScopeSystem),
		)

		It("creates a virtual environment in the scope describe reports", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "python3")
			req := sdktest.NewRequest("create-venv").Item(main.PipItem{Name: "myvenv", User: true}).Build()

			_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("python3")).To(Equal([]sdktest.Call{{Args: []string{"-m", "venv", "myvenv"}}}))
			desc, err := sdktest.DescribeProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
		})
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

	It("returns one result per item for search with multiple operands and looks up each name", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq("search", "web", "server"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
			{Args: []string{"index", "versions", "web"}},
			{Args: []string{"index", "versions", "server"}},
		}))
	})

	It("reports each query item by its own lookup", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		recorder.Script("pip", []string{"index", "versions", "nosuchpkg"}, sdktest.Response{ExitCode: 1})
		req := sdktest.NewRequest("search").Items(main.PipItem{Query: "nosuchpkg"}, main.PipItem{Query: "web"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).To(HaveOccurred())
		result, ok := resp.ResultFor("nosuchpkg")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		result, ok = resp.ResultFor("web")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	It("claims no result for an item it never looked up", func() {
		sdktest.NewRecorder(GinkgoT(), "pip")
		req := sdktest.NewRequest("search").Settings(main.PipSettings{Query: "web"}).Items(main.PipItem{}).Build()
		resp, _ := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(resp.Results).NotTo(ContainElement(sdk.Result{Status: sdk.StatusInstalled}))
	})

	It("fails a search when pip finds no matching package", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		recorder.Script("pip", []string{"index", "versions", "nosuchpkg"}, sdktest.Response{
			ExitCode: 1, Stderr: "ERROR: No matching distribution found for nosuchpkg\n",
		})
		resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq("search", "nosuchpkg", "web"))
		Expect(err).To(MatchError(ContainSubstring("failed to look up nosuchpkg")))
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[1]).To(Equal(sdk.Result{Item: "web", Status: sdk.StatusInstalled}))
		Expect(recorder.Calls("pip")).To(HaveLen(2))
	})
})
