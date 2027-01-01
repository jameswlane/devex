package main_test

import (
	"context"
	"os"

	main "github.com/jameswlane/devex/packages/package-manager-pip"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Truthful pip status reporting", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("VIRTUAL_ENV", "")
		GinkgoT().Setenv("CONDA_DEFAULT_ENV", "")
	})

	Describe("uninstall", func() {
		It("returns not_installed with no changes when a package was not installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
			)

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "not-there-xyz"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "not-there-xyz",
				Status: sdk.StatusNotInstalled,
			}}))
		})

		It("normalizes names by PEP 503 and reports only packages that actually disappeared", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"my-pkg-name","version":"2.1.0"}]`},
				sdktest.Response{Stdout: `[]`},
			)

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(sdk.PackagesItem{ID: "combo", Packages: []string{"My_Pkg.Name[extra]==2.1.0", "absent-one"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "combo",
				Status: sdk.StatusRemoved,
				Changes: []sdk.Change{{
					Kind:   "package",
					Action: "removed",
					Name:   "My_Pkg.Name[extra]==2.1.0",
				}},
			}}))
		})

		It("reports a removed copy when another one takes its place", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0","location":"/home/u/.local"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0","location":"/usr/lib/python3"}]`},
			)

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "requests"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
		})

		It("lists without --user in user scope so uninstall reports non-user packages removed by pip", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[]`},
			)

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Scope("user").
				Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "requests",
				Status: sdk.StatusRemoved,
				Changes: []sdk.Change{{
					Kind:   "package",
					Action: "removed",
					Name:   "requests",
				}},
			}}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
				{Args: []string{"uninstall", "-y", "requests"}, ElevationRequested: false},
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: false},
			}))
		})

		It("reports requirements-file removals from the unexplained diff and not_installed when nothing disappears", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("reqs.txt", []byte("requests\nabsent\n"), 0o600)).To(Succeed())

			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			setList := scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"click","version":"8.1.7"}]`},
				sdktest.Response{Stdout: `[]`},
			)
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "reqs-app"}, Requirements: "reqs.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{
					Item:    "click",
					Status:  sdk.StatusRemoved,
					Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: "click"}},
				},
				{
					Item:    "reqs-app",
					Status:  sdk.StatusRemoved,
					Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: "requests"}},
				},
			}))

			recorder.Reset()
			setList(
				sdktest.Response{Stdout: `[]`},
				sdktest.Response{Stdout: `[]`},
			)
			missingReq := sdktest.NewRequest(sdk.CommandUninstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "reqs-app"}, Requirements: "reqs.txt"}).
				Build()
			resp, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), missingReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "reqs-app",
				Status: sdk.StatusNotInstalled,
			}}))
		})

		It("gives each requirements file only the packages it names", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("a.txt", []byte("# beta is in the other file\nAlpha==1.0 ; python_version > '3'\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile("b.txt", []byte("beta\n"), 0o600)).To(Succeed())
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"alpha","version":"1.0"}]`},
				sdktest.Response{Stdout: `[]`},
			)
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "a"}, Requirements: "a.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "b"}, Requirements: "b.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "a", Status: sdk.StatusRemoved, Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: "alpha"}}},
				{Item: "b", Status: sdk.StatusNotInstalled},
			}))
		})

		It("reports a removed package for the item and for the requirements file that name it", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("both.txt", []byte("alpha\n"), 0o600)).To(Succeed())
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"alpha","version":"1.0"},{"name":"beta","version":"2.0"}]`},
				sdktest.Response{Stdout: `[]`},
			)
			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(sdk.PackagesItem{ID: "named", Packages: []string{"alpha", "beta"}}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "file"}, Requirements: "both.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			alpha := sdk.Change{Kind: "package", Action: "removed", Name: "alpha"}
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "named", Status: sdk.StatusRemoved, Changes: []sdk.Change{alpha, {Kind: "package", Action: "removed", Name: "beta"}}},
				{Item: "file", Status: sdk.StatusRemoved, Changes: []sdk.Change{alpha}},
			}))
		})

		It("fails before running pip when before-list fails, and reports unchecked without claiming removal when after-list fails", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "-v", "--format=json"}, sdktest.Response{
				ExitCode: 1,
				Stderr:   "ERROR: broken pip\n",
			})

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "requests"))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "-v", "--format=json"}, ElevationRequested: true},
			}))
			for _, res := range resp.Results {
				Expect(res.Status).NotTo(Equal(sdk.StatusRemoved))
			}

			recorder.Reset()
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{ExitCode: 1, Stderr: "ERROR: list failed after uninstall\n"},
			)
			resp, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "requests"))
			Expect(err).To(MatchError(And(
				ContainSubstring("ran"),
				ContainSubstring("could not be checked"),
			)))
			for _, res := range resp.Results {
				Expect(res.Status).NotTo(Equal(sdk.StatusRemoved))
			}
		})
	})

	Describe("install, ensure-installed, and upgrade truthfulness", func() {
		It("uses pip show on user-scope ensure-installed so system site-packages count as already installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"show", "requests"}, sdktest.Response{
				Stdout: "Name: requests\nVersion: 2.31.0\nLocation: /usr/lib/python3/dist-packages\n",
			})

			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Scope("user").
				Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "requests",
				Status: sdk.StatusAlreadyInstalled,
			}}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"show", "requests"}},
			}))
		})

		It("reports what a requirements file from the settings installed next to a named package", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("extra.txt", []byte("alpha\n"), 0o600)).To(Succeed())
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"alpha","version":"1.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "requests"}).
				Settings(main.PipSettings{Requirements: "extra.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "requests", Status: sdk.StatusAlreadyInstalled},
				{Item: "extra.txt", Status: sdk.StatusInstalled, Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: "alpha", Version: "1.0"}}},
			}))
		})

		It("reports an installed package for the item and for the requirements file that name it", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("both.txt", []byte("alpha\n"), 0o600)).To(Succeed())
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[]`},
				sdktest.Response{Stdout: `[{"name":"alpha","version":"1.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "alpha"}).
				Settings(main.PipSettings{Requirements: "both.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			alpha := []sdk.Change{{Kind: "package", Action: "installed", Name: "alpha", Version: "1.0"}}
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "alpha", Status: sdk.StatusInstalled, Changes: alpha},
				{Item: "both.txt", Status: sdk.StatusInstalled, Changes: alpha},
			}))
		})

		It("credits a package to the file whose include names it", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.Mkdir("sub", 0o750)).To(Succeed())
			Expect(os.WriteFile("a.txt", []byte("-r sub/nested.txt\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile("sub/nested.txt", []byte("alpha==1.0\n-r ../a.txt\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile("empty.txt", []byte("# empty\n"), 0o600)).To(Succeed())
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[]`},
				sdktest.Response{Stdout: `[{"name":"alpha","version":"1.0"},{"name":"dep","version":"3.0"}]`},
			)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "a"}, Requirements: "a.txt"}).
				Settings(main.PipSettings{Requirements: "empty.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "a", Status: sdk.StatusInstalled, Changes: []sdk.Change{
					{Kind: "package", Action: "installed", Name: "alpha", Version: "1.0"},
					{Kind: "package", Action: "installed", Name: "dep", Version: "3.0"},
				}},
				{Item: "empty.txt", Status: sdk.StatusAlreadyInstalled},
			}))
		})

		DescribeTable("reports only the upgrades that changed something", func(all bool, after string, want ...sdk.Result) {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--outdated", "--format=json"}, sdktest.Response{Stdout: `[{"name":"idna"},{"name":"six"}]`})
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"pip","version":"25.3"},{"name":"idna","version":"2.8"},{"name":"six","version":"1.16.0"}]`},
				sdktest.Response{Stdout: after},
			)
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(),
				sdktest.NewRequest(sdk.CommandUpgrade).Settings(main.PipSettings{All: all}).Build())
			if after == "broken" {
				Expect(err).To(MatchError(ContainSubstring("could not be checked")))
				Expect(resp.Results).To(HaveEach(HaveField("Status", sdk.StatusFailed)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal(want))
		},
			Entry("pip is current", false, `[{"name":"pip","version":"25.3"}]`, sdk.Result{Item: "pip", Status: sdk.StatusAlreadyInstalled}),
			Entry("pip is upgraded", false, `[{"name":"pip","version":"26.0"}]`,
				sdk.Result{Item: "pip", Status: sdk.StatusUpgraded, Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: "pip", Version: "26.0"}}}),
			Entry("all", true, `[{"name":"pip","version":"25.3"},{"name":"idna","version":"3.0"},{"name":"six","version":"1.16.0"}]`,
				sdk.Result{Item: "pip", Status: sdk.StatusAlreadyInstalled},
				sdk.Result{Item: "idna", Status: sdk.StatusUpgraded, Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: "idna", Version: "3.0"}}},
				sdk.Result{Item: "six", Status: sdk.StatusAlreadyInstalled}),
			Entry("all, with a new dependency", true, `[{"name":"pip","version":"25.3"},{"name":"idna","version":"3.0"},{"name":"six","version":"1.16.0"},{"name":"beta","version":"2.0"}]`,
				sdk.Result{Item: "pip", Status: sdk.StatusAlreadyInstalled},
				sdk.Result{Item: "idna", Status: sdk.StatusUpgraded, Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: "idna", Version: "3.0"}}},
				sdk.Result{Item: "six", Status: sdk.StatusAlreadyInstalled},
				sdk.Result{Item: "beta", Status: sdk.StatusInstalled, Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: "beta", Version: "2.0"}}}),
			Entry("a list that fails afterwards", true, "broken"),
		)

		It("does not report a marker-excluded requirement as installed", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("marker.txt", []byte("foo; python_version<\"3\"\n"), 0o600)).To(Succeed())

			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[]`},
				sdktest.Response{Stdout: `[]`},
			)

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "marker-app"}, Requirements: "marker.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "marker-app",
				Status: sdk.StatusAlreadyInstalled,
			}}))
		})

		It("reports only newly installed named packages and omits transitive dependencies", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.0"},{"name":"click","version":"8.1.7"},{"name":"urllib3","version":"2.2.0"}]`},
			)

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "bundle", Packages: []string{"requests", "click"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "bundle",
				Status: sdk.StatusInstalled,
				Changes: []sdk.Change{{
					Kind:    "package",
					Action:  "installed",
					Name:    "click",
					Version: "8.1.7",
				}},
			}}))
		})

		It("reports a missing named package on upgrade as installed, an unchanged one as already_installed, and a version bump as upgraded", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.31.0"},{"name":"click","version":"8.1.7"}]`},
				sdktest.Response{Stdout: `[{"name":"requests","version":"2.32.3"},{"name":"click","version":"8.1.7"},{"name":"absent","version":"1.0.0"}]`},
			)

			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Item(sdk.PackagesItem{ID: "absent", Packages: []string{"absent"}}).
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Item(sdk.PackagesItem{ID: "requests", Packages: []string{"requests"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{
					Item:    "absent",
					Status:  sdk.StatusInstalled,
					Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: "absent", Version: "1.0.0"}},
				},
				{
					Item:   "click",
					Status: sdk.StatusAlreadyInstalled,
				},
				{
					Item:    "requests",
					Status:  sdk.StatusUpgraded,
					Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: "requests", Version: "2.32.3"}},
				},
			}))
		})

		It("upgrades a requirements file containing URLs, local paths, and editable installs without failing", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("editable.txt", []byte("-e .\n./localpkg\nhttps://example.invalid/demo-1.0.whl\n"), 0o600)).To(Succeed())

			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			scriptPipListSequence(GinkgoT(), recorder,
				sdktest.Response{Stdout: `[{"name":"demo","version":"1.0.0"}]`},
				sdktest.Response{Stdout: `[{"name":"demo","version":"1.1.0"},{"name":"localpkg","version":"0.1.0"}]`},
			)

			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "editable-app"}, Requirements: "editable.txt"}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:   "editable-app",
				Status: sdk.StatusUpgraded,
				Changes: []sdk.Change{
					{Kind: "package", Action: "upgraded", Name: "demo", Version: "1.1.0"},
					{Kind: "package", Action: "installed", Name: "localpkg", Version: "0.1.0"},
				},
			}}))
		})
	})
})
