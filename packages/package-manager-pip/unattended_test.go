package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	main "github.com/jameswlane/devex/packages/package-manager-pip"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptPipListSequence returns a setter that serves each response in turn to
// consecutive calls to `pip list -v --format=json`, keeping the last response for
// any further calls.
func scriptPipListSequence(t GinkgoTInterface, recorder *sdktest.Recorder, responses ...sdktest.Response) func(...sdktest.Response) {
	t.Helper()
	orig := sdk.NewCommandContext
	t.Cleanup(func() { sdk.NewCommandContext = orig })
	var seq []sdktest.Response
	var index int
	set := func(next ...sdktest.Response) {
		seq = next
		index = 0
		if len(seq) > 0 {
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, seq[0])
		}
	}
	set(responses...)
	sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		listArgs := []string{"list", "-v", "--format=json"}
		isPipList := (name == "pip" && slices.Equal(args, listArgs)) ||
			(len(args) > len(listArgs) && args[len(args)-len(listArgs)-1] == "pip" && slices.Equal(args[len(args)-len(listArgs):], listArgs))
		if isPipList && len(seq) > 0 {
			i := index
			if i >= len(seq) {
				i = len(seq) - 1
			}
			index++
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, seq[i])
		}
		return orig(ctx, name, args...)
	}
	return set
}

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

		recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: "[]"})
		_, err := sdktest.RunProvider(context.Background(), plugin, pipPkgReq(sdk.CommandInstall, "requests"))
		Expect(err).To(Succeed())

		recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`})
		_, err = sdktest.RunProvider(context.Background(), plugin, pipPkgReq(sdk.CommandUninstall, "requests"))
		Expect(err).To(Succeed())

		_, err = sdktest.RunProvider(context.Background(), plugin, pipPkgReq("update", "requests"))
		Expect(err).To(Succeed())

		Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			{Args: []string{"--no-input", "install", "requests"}, ElevationRequested: true},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			{Args: []string{"--no-input", "uninstall", "-y", "requests"}, ElevationRequested: true},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			{Args: []string{"--no-input", "install", "--upgrade", "pip"}, ElevationRequested: true},
			{Args: []string{"--no-input", "install", "--upgrade", "requests"}, ElevationRequested: true},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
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

	Describe("a package with a version or extras (#1531)", func() {
		var recorder *sdktest.Recorder
		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"show", "six"}, sdktest.Response{Stdout: "Name: six\nVersion: 1.16.0\nSummary: Python 2 and 3 utilities\n"})
			recorder.Script("pip", []string{"show", "absent"}, sdktest.Response{Stderr: "WARNING: Package(s) not found: absent\n", ExitCode: 1})
		})

		DescribeTable("is looked up by name", func(specifier string, want sdk.ResultStatus) {
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandIsInstalled, specifier))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: specifier, Status: want}}))
		},
			Entry("installed version", "six==1.16.0", sdk.StatusInstalled),
			Entry("extras of another version", "six[socks]==1.17.0", sdk.StatusNotInstalled),
			Entry("another version", "six==1.17.0", sdk.StatusNotInstalled),
			Entry("missing package", "absent==1.0", sdk.StatusNotInstalled),
		)

		DescribeTable("needs the packages of its extras too", func(answer sdktest.Response, want sdk.ResultStatus) {
			const specifier = "six[socks]==1.16.0"
			recorder.Script("pip", []string{"install", "--dry-run", "--quiet", "--no-index", "--report", "-", specifier}, answer)
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandIsInstalled, specifier))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: specifier, Status: want}}))
		},
			Entry("installed", sdktest.Response{Stdout: `{"install": []}`}, sdk.StatusInstalled),
			Entry("missing", sdktest.Response{Stderr: "ERROR: No matching distribution found for PySocks", ExitCode: 1}, sdk.StatusNotInstalled),
			Entry("a pip that can't tell", sdktest.Response{Stderr: "no such option: --dry-run", ExitCode: 2}, sdk.StatusNotInstalled),
		)

		It("lets DevEx skip a repeated install", func() {
			Expect(main.NewPipPlugin().Info().Catalog.ProbeTracked).To(BeTrue())
		})

		It("is installed again only when another version is there", func() {
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: `[{"name":"six","version":"1.16.0"}]`})
			_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandEnsureInstalled, "six==1.16.0", "six==1.17.0"))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(ContainElement(HaveField("Args", []string{"install", "six==1.17.0"})))
		})
	})

	Describe("a failed pip upgrade (#1541)", func() {
		var recorder *sdktest.Recorder
		BeforeEach(func() {
			recorder = sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"pip","version":"24.0"},{"name":"idna","version":"2.8"},{"name":"six","version":"1.16.0"}]`},
				sdktest.Response{Stdout: `[{"name":"pip","version":"25.3"},{"name":"idna","version":"3.0"},{"name":"six","version":"1.17.0"}]`},
			)
			recorder.Script("pip", []string{"install", "--upgrade", "pip"}, sdktest.Response{ExitCode: 7})
			recorder.Script("pip", []string{"list", "--outdated", "--format=json"}, sdktest.Response{
				Stdout: `[{"name": "pip", "version": "24.0"}, {"name": "idna", "version": "2.8"}, {"name": "six", "version": "1.16.0"}]`,
			})
		})
		expectStatus := func(resp sdk.Response, item string, want sdk.ResultStatus) {
			GinkgoHelper()
			result, ok := resp.ResultFor(item)
			Expect(ok).To(BeTrue(), "no result for %s", item)
			Expect(result.Status).To(Equal(want), item)
		}
		update := func(settings main.PipSettings, pkgs ...string) (sdk.Response, error) {
			settings.User = true
			req := sdktest.NewRequest("update").Settings(settings)
			for _, pkg := range pkgs {
				req.Item(sdk.PackagesItem{ID: pkg})
			}
			return sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req.Build())
		}

		It("fails when pip itself was the request", func() {
			resp, err := update(main.PipSettings{})
			Expect(err).To(MatchError(ContainSubstring("failed to update pip")))
			expectStatus(resp, "pip", sdk.StatusFailed)
		})

		It("fails with all, and still updates the rest", func() {
			resp, err := update(main.PipSettings{All: true})
			Expect(err).To(MatchError(ContainSubstring("failed to update pip")))
			expectStatus(resp, "pip", sdk.StatusFailed)
			expectStatus(resp, "idna", sdk.StatusUpgraded)
			expectStatus(resp, "six", sdk.StatusUpgraded)
		})

		It("stays a warning for named packages, which have their own result", func() {
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"six","version":"1.16.0"}]`},
				sdktest.Response{Stdout: `[{"name":"six","version":"1.17.0"}]`},
			)
			resp, err := update(main.PipSettings{}, "six")
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			expectStatus(resp, "six", sdk.StatusUpgraded)
		})

		It("reports a package that all could not update", func() {
			recorder.Script("pip", []string{"install", "--upgrade", "pip"}, sdktest.Response{})
			recorder.Script("pip", []string{"install", "--upgrade", "idna"}, sdktest.Response{ExitCode: 1})
			resp, err := update(main.PipSettings{All: true})
			Expect(err).To(MatchError(ContainSubstring("failed to update idna")))
			expectStatus(resp, "pip", sdk.StatusUpgraded)
			expectStatus(resp, "idna", sdk.StatusFailed)
			expectStatus(resp, "six", sdk.StatusUpgraded)
		})
	})

	It("updates all with the pip that listed the packages", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip")
		list := []string{"list", "--outdated", "--format=json"}
		recorder.Script("pip", list, sdktest.Response{Stdout: `[{"name": "six"}]`})
		scriptPipListSequence(GinkgoT(), recorder, sdktest.Response{Stdout: "[]"})
		req := sdktest.NewRequest("update").Settings(main.PipSettings{All: true}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("pip")).To(HaveEach(HaveField("ElevationRequested", true)))
		Expect(recorder.Calls("pip")).To(ContainElement(HaveField("Args", list)))
	})

	It("honors user scope and upgrade settings on batch install", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "pip", "which")
		scriptPipListSequence(GinkgoT(), recorder,
			sdktest.Response{Stdout: "[]"},
			sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"click","version":"8.1.7"}]`},
		)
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
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
			{Args: []string{"install", "--user", "--upgrade", "requests", "click"}, ElevationRequested: false},
			{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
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
					recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: "[]"})
					recorder.Script("pip", []string{"list", "--user", "--format=json"}, sdktest.Response{Stdout: "[]"})
					req := sdktest.NewRequest(command).Item(item).Settings(settings).Scope(scope).Build()

					_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
					Expect(err).NotTo(HaveOccurred())
					Expect(recorder.Calls("pip")).To(ContainElement(sdktest.Call{
						Args: want, ElevationRequested: described == sdk.ScopeSystem,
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
		recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{Stdout: "Name: requests\nVersion: 2.32.0\n"})
		recorder.Script("pip", []string{"show", "click"}, sdktest.Response{ExitCode: 1, Stderr: "WARNING: Package(s) not found: click\n"})
		scriptPipListSequence(GinkgoT(), recorder,
			sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
			sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"click","version":"8.1.7"}]`},
		)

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

	DescribeTable("rejects unexpected names before running pip or Python", func(ctx SpecContext, req sdk.Request, message string) {
		GinkgoT().Chdir(GinkgoT().TempDir())
		recorder := sdktest.NewRecorder(GinkgoT(), "pip", "python3", "python", "which")
		plugin := main.NewPipPlugin()
		for _, dryRun := range []bool{false, true} {
			req.Options.DryRun = dryRun
			_, err := sdktest.RunProvider(ctx, plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
		}
		if req.Command == "create-venv" {
			_, err := sdktest.DescribeProvider(ctx, plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
		}
		for _, cmd := range []string{"pip", "python3", "python", "which"} {
			Expect(recorder.Calls(cmd)).To(BeEmpty(), cmd)
		}
	},
		Entry("list", pipPkgReq(sdk.CommandList, "requests"), "list takes no arguments"),
		Entry("two files", pipPkgReq("freeze", "one.txt", "two.txt"), "freeze takes at most one file"),
		Entry("two files in one item", sdktest.NewRequest("freeze").Item(sdk.PackagesItem{ID: "both", Packages: []string{"one.txt", "two.txt"}}).Build(), "freeze takes at most one file"),
		Entry("file and setting", sdktest.NewRequest("freeze").Item(sdk.PackagesItem{ID: "one.txt"}).Settings(main.PipSettings{File: "two.txt"}).Build(), "freeze got a file as an argument and another from --file or your config"),
		Entry("two environments", pipPkgReq("create-venv", "one", "two"), "create-venv takes at most one name"),
		Entry("two environments in one item", sdktest.NewRequest("create-venv").Item(sdk.PackagesItem{ID: "both", Packages: []string{"one", "two"}}).Build(), "create-venv takes at most one name"),
		Entry("name and setting", sdktest.NewRequest("create-venv").Item(sdk.PackagesItem{ID: "one"}).Settings(main.PipSettings{Name: "two"}).Build(), "create-venv got a name as an argument and another from --name or your config"),
	)

	DescribeTable("uses the default or a single positional name", func(ctx SpecContext, req sdk.Request, id string) {
		GinkgoT().Chdir(GinkgoT().TempDir())
		sdktest.NewRecorder(GinkgoT(), "pip", "python3", "which")
		resp, err := sdktest.RunProvider(ctx, main.NewPipPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(And(HaveField("Item", id), HaveField("Status", sdk.StatusInstalled))))
	},
		Entry("list", pipPkgReq(sdk.CommandList), "pip"),
		Entry("default file", pipPkgReq("freeze"), "requirements.txt"),
		Entry("named file", pipPkgReq("freeze", "one.txt"), "one.txt"),
		Entry("default environment", pipPkgReq("create-venv"), "venv"),
		Entry("named environment", pipPkgReq("create-venv", "one"), "one"),
		Entry("file of a named item", sdktest.NewRequest("freeze").Item(map[string]string{"id": "reqs", "file": "one.txt"}).Build(), "reqs"),
		Entry("environment of a named item", sdktest.NewRequest("create-venv").Item(map[string]string{"id": "env", "name": "one"}).Build(), "env"),
	)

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

	Describe("requirements files (#1436)", func() {
		BeforeEach(func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			for _, name := range []string{"a.txt", "b.txt", "base.txt", "opts.txt"} {
				Expect(os.WriteFile(name, []byte("requests\n"), 0o600)).To(Succeed())
			}
		})

		It("installs two requirements files in one pip call and reports one result per app", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-b"}, Requirements: "b.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a-dup"}, Requirements: "a.txt"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "-r", "a.txt", "-r", "b.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(3))
			for _, id := range []string{"app-a", "app-b", "app-a-dup"} {
				res, ok := resp.ResultFor(id)
				Expect(ok).To(BeTrue(), "expected result for %s", id)
				Expect(res.Status).To(Equal(sdk.StatusInstalled))
			}
		})

		It("installs a requirements file item alongside a package list item", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"flask","version":"3.0.0"},{"name":"numpy","version":"2.0.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
				Item(sdk.PackagesItem{ID: "web-tools", Packages: []string{"requests", "flask"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "requests", "flask", "-r", "a.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("ml-app"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[1].Item).To(Equal("web-tools"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		})

		It("installs both packages and a requirements file from the same item", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"click","version":"8.1.7"},{"name":"requests","version":"2.32.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{
					PackagesItem: sdk.PackagesItem{ID: "combo-app", Packages: []string{"click"}},
					Requirements: "a.txt",
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "click", "-r", "a.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("combo-app"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})

		It("places the settings requirements file first without hiding items", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"numpy","version":"2.0.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Settings(main.PipSettings{Requirements: "base.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
				Item(sdk.PackagesItem{ID: "web", Packages: []string{"requests"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "requests", "-r", "base.txt", "-r", "a.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			// Neither file names numpy, so either one can have installed it.
			Expect(resp.Results).To(HaveLen(3))
			for i, item := range []string{"app-a", "web", "base.txt"} {
				Expect(resp.Results[i].Item).To(Equal(item))
				Expect(resp.Results[i].Status).To(Equal(sdk.StatusInstalled))
			}
		})

		It("names the result after a file from item options when ID and packages are omitted", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			setList := scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
			)
			item := main.PipItem{
				PackagesItem: sdk.PackagesItem{Options: map[string]any{"r": "opts.txt"}},
			}
			req := sdktest.NewRequest(sdk.CommandInstall).Item(item).Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "-r", "opts.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("opts.txt"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

			recorder.Reset()
			setList(
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: "[]"},
			)
			uninstallReq := sdktest.NewRequest(sdk.CommandUninstall).Item(item).Build()
			resp, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), uninstallReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"uninstall", "-y", "-r", "opts.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("opts.txt"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
		})

		It("probes packages and always passes requirements files on ensure-installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{Stdout: "Name: requests\nVersion: 2.32.0\n"})
			recorder.Script("pip", []string{"show", "click"}, sdktest.Response{ExitCode: 1, Stderr: "WARNING: Package(s) not found: click\n"})
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"click","version":"8.1.7"},{"name":"numpy","version":"2.0.0"}]`},
			)

			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
				Item(main.PipItem{
					PackagesItem: sdk.PackagesItem{ID: "combo-app", Packages: []string{"requests"}},
					Requirements: "b.txt",
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"show", "requests"}},
				{Args: []string{"show", "click"}},
				{Args: []string{"show", "requests"}},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "click", "-r", "a.txt", "-r", "b.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			Expect(resp.Results).To(HaveLen(4))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[2]).To(SatisfyAll(
				HaveField("Item", "ml-app"),
				HaveField("Status", sdk.StatusInstalled),
			))
			Expect(resp.Results[3]).To(SatisfyAll(
				HaveField("Item", "combo-app"),
				HaveField("Status", sdk.StatusInstalled),
			))
		})

		It("honors user scope for combined requirements and package installs", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: "[]"},
				sdktest.Response{Stdout: `[{"name":"click","version":"8.1.7"},{"name":"requests","version":"2.32.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Scope("user").
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
				{Args: []string{"install", "--user", "click", "-r", "a.txt"}, ElevationRequested: false},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
			}))
		})

		It("fails without running pip when a second requirements file is missing", func() {
			for _, cmd := range []string{
				sdk.CommandInstall,
				sdk.CommandEnsureInstalled,
				sdk.CommandUninstall,
				sdk.CommandUpgrade,
			} {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				req := sdktest.NewRequest(cmd).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-missing"}, Requirements: "missing.txt"}).
					Build()

				_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(err).To(MatchError(ContainSubstring("missing.txt")), "command %s should name missing file", cmd)
				Expect(recorder.Calls("pip")).To(BeEmpty(), "command %s should not invoke pip", cmd)
			}
		})

		It("reports no installed result when pip fails", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: "[]"})
			recorder.Script("pip", []string{"install", "-r", "a.txt", "-r", "b.txt"}, sdktest.Response{
				ExitCode: 1,
				Stderr:   "ERROR: Could not install packages\n",
			})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-b"}, Requirements: "b.txt"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			for _, res := range resp.Results {
				Expect(res.Status).NotTo(Equal(sdk.StatusInstalled))
				Expect(res.Status).To(Equal(sdk.StatusFailed))
			}
		})

		It("supports dry-run and describe for mixed requirements files and packages", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			req := sdktest.NewRequest(sdk.CommandInstall).
				Settings(main.PipSettings{Requirements: "base.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
				Item(main.PipItem{
					PackagesItem: sdk.PackagesItem{ID: "combo", Packages: []string{"click"}},
					Requirements: "b.txt",
				}).
				DryRun(true).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("pip")).To(BeEmpty())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("app-a"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[1].Item).To(Equal("combo"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))

			desc, err := sdktest.DescribeProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			var targets []string
			for _, action := range desc.Actions {
				targets = append(targets, action.Target)
			}
			Expect(targets).To(ConsistOf("click", "base.txt", "a.txt", "b.txt"))
			Expect(desc.Actions).To(HaveLen(4))

			for _, cmd := range []string{sdk.CommandUninstall, sdk.CommandUpgrade} {
				cmdReq := sdktest.NewRequest(cmd).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
					Item(main.PipItem{
						PackagesItem: sdk.PackagesItem{ID: "combo", Packages: []string{"click"}},
						Requirements: "b.txt",
					}).
					DryRun(true).
					Build()
				cmdResp, cmdErr := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), cmdReq)
				Expect(cmdErr).NotTo(HaveOccurred())
				Expect(cmdResp.Results).To(HaveLen(2))
				Expect(cmdResp.Results[0].Item).To(Equal("app-a"))
				Expect(cmdResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
				Expect(cmdResp.Results[1].Item).To(Equal("combo"))
				Expect(cmdResp.Results[1].Status).To(Equal(sdk.StatusPlanned))

				cmdDesc, descErr := sdktest.DescribeProvider(context.Background(), main.NewPipPlugin(), cmdReq)
				Expect(descErr).NotTo(HaveOccurred())
				var cmdTargets []string
				for _, action := range cmdDesc.Actions {
					cmdTargets = append(cmdTargets, action.Target)
				}
				Expect(cmdTargets).To(ConsistOf("click", "a.txt", "b.txt"))
			}
			Expect(recorder.Calls("pip")).To(BeEmpty())
		})

		It("uninstalls and upgrades requirements items without naming the app", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			setList := scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"click","version":"8.1.7"},{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: "[]"},
			)
			items := []any{
				main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"},
				main.PipItem{
					PackagesItem: sdk.PackagesItem{ID: "combo-app", Packages: []string{"click"}},
					Requirements: "b.txt",
				},
			}

			uninstallReq := sdktest.NewRequest(sdk.CommandUninstall).Items(items...).Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), uninstallReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("ml-app"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[1].Item).To(Equal("combo-app"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"uninstall", "-y", "click", "-r", "a.txt", "-r", "b.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))

			recorder.Reset()
			setList(
				sdktest.Response{Stdout: `[{"name":"click","version":"8.1.7"},{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[{"name":"click","version":"8.2.0"},{"name":"requests","version":"2.33.0"}]`},
			)
			upgradeReq := sdktest.NewRequest(sdk.CommandUpgrade).Items(items...).Build()
			resp, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), upgradeReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("ml-app"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[1].Item).To(Equal("combo-app"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "pip"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "click", "-r", "a.txt", "-r", "b.txt"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
		})

		It("leaves the settings requirements file out of uninstall and upgrade", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{Stdout: `[{"name":"click","version":"8.1.7"}]`})
			request := func(cmd string) sdk.Request {
				return sdktest.NewRequest(cmd).
					Settings(main.PipSettings{Requirements: "base.txt"}).
					Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
					Build()
			}

			for _, cmd := range []string{sdk.CommandUninstall, sdk.CommandUpgrade} {
				desc, err := sdktest.DescribeProvider(context.Background(), main.NewPipPlugin(), request(cmd))
				Expect(err).NotTo(HaveOccurred())
				Expect(desc.Actions).To(HaveLen(1))
				Expect(desc.Actions[0].Target).To(Equal("click"))

				_, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), request(cmd))
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"uninstall", "-y", "click"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "pip"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "click"}, ElevationRequested: true},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
		})

		Describe("is-installed for requirements files", func() {
			dryRunArgs := func(file string) []string {
				return []string{"install", "--dry-run", "--quiet", "--no-index", "--report", "-", "-r", file}
			}

			It("fails only the item whose requirements file is missing", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{Stdout: `{"install":[]}`})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-missing"}, Requirements: "missing.txt"}).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
					Build()

				resp, _ := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(resp.Results).To(HaveLen(2))
				Expect(resp.Results[0]).To(SatisfyAll(
					HaveField("Item", "app-missing"),
					HaveField("Status", sdk.StatusFailed),
					HaveField("Error", ContainSubstring("missing.txt")),
				))
				Expect(resp.Results[1]).To(Equal(sdk.Result{Item: "app-a", Status: sdk.StatusInstalled}))
			})

			It("says which pip is needed when pip has no --dry-run", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					ExitCode: 2,
					Stderr:   "\nUsage:\n  pip install [options]\n\nno such option: --dry-run\n",
				})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "app-a"}, Requirements: "a.txt"}).
					Build()

				resp, _ := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				Expect(resp.Results[0].Error).To(Equal("checking requirements file a.txt needs pip 22.2 or newer"))
			})

			It("reports installed when pip dry-run report has an empty install list and never calls pip show for the app", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					Stdout: `{"install":[]}` + "\n",
					Stderr: "WARNING: Running pip as the 'root' user can result in broken permissions\n",
				})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{
					{Item: "ml-app", Status: sdk.StatusInstalled},
				}))
				Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
					{Args: dryRunArgs("a.txt")},
				}))
			})

			It("reports not_installed when pip exits 1 with No matching distribution found", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					ExitCode: 1,
					Stderr:   "ERROR: Could not find a version that satisfies the requirement flask\nERROR: No matching distribution found for flask\n",
				})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{
					{Item: "ml-app", Status: sdk.StatusNotInstalled},
				}))
				Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
					{Args: dryRunArgs("a.txt")},
				}))
			})

			It("reports not_installed when pip dry-run report has a non-empty install list", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					Stdout: `{"install":[{"metadata":{"name":"flask"}}]}`,
				})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{
					{Item: "ml-app", Status: sdk.StatusNotInstalled},
				}))
				Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
					{Args: dryRunArgs("a.txt")},
				}))
			})

			It("requires both packages and requirements file to be installed for a combined item", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				recorder.Script("pip", []string{"show", "click"}, sdktest.Response{
					Stderr:   "WARNING: Package(s) not found: click\n",
					ExitCode: 1,
				})
				recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{Stdout: "Name: requests\n"})
				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					Stdout: `{"install":[]}`,
				})

				req := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{
						PackagesItem: sdk.PackagesItem{ID: "combo-missing-pkg", Packages: []string{"click"}},
						Requirements: "a.txt",
					}).
					Item(main.PipItem{
						PackagesItem: sdk.PackagesItem{ID: "combo-installed", Packages: []string{"requests"}},
						Requirements: "a.txt",
					}).
					Build()

				resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{
					{Item: "combo-missing-pkg", Status: sdk.StatusNotInstalled},
					{Item: "combo-installed", Status: sdk.StatusInstalled},
				}))
				Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
					{Args: []string{"show", "click"}},
					{Args: []string{"show", "requests"}},
					{Args: dryRunArgs("a.txt")},
				}))
			})

			It("returns an error for an invalid requirements file path or invalid file content", func() {
				recorder := sdktest.NewRecorder(GinkgoT(), "pip")
				badPathReq := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: filepath.Join("..", "evil.txt")}).
					Build()

				_, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), badPathReq)
				Expect(err).To(MatchError(ContainSubstring("invalid requirements file path")))
				Expect(recorder.Calls("pip")).To(BeEmpty())

				recorder.Script("pip", dryRunArgs("a.txt"), sdktest.Response{
					ExitCode: 1,
					Stderr:   "ERROR: Invalid requirement: '===' (from line 1 of a.txt)\n",
				})
				badContentReq := sdktest.NewRequest(sdk.CommandIsInstalled).
					Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "ml-app"}, Requirements: "a.txt"}).
					Build()

				_, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), badContentReq)
				Expect(err).To(MatchError(ContainSubstring("Invalid requirement")))
			})
		})
	})
})
