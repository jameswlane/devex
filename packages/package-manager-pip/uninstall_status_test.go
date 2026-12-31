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
		It("returns not_installed with no changes and skips pip uninstall for a missing package", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{Stdout: `[{"name":"other","version":"1.0.0"}]`})

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "not-there-xyz"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "not-there-xyz", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
			}))
		})

		It("normalizes names by PEP 503 and reports only packages that were really removed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"my-pkg-name","version":"2.1.0"},{"name":"requests","version":"2.32.0"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(sdk.PackagesItem{
					ID:       "bundle",
					Packages: []string{"My_Pkg.Name[extra]==2.1.0", "absent-one"},
				}).
				Item(sdk.PackagesItem{
					ID:       "gone",
					Packages: []string{"missing-a", "missing-b"},
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{
					Item:    "bundle",
					Status:  sdk.StatusRemoved,
					Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: "My_Pkg.Name[extra]==2.1.0"}},
				},
				{
					Item:   "gone",
					Status: sdk.StatusNotInstalled,
				},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
				{Args: []string{"uninstall", "-y", "My_Pkg.Name[extra]==2.1.0"}, ElevationRequested: true},
			}))
		})

		It("handles requirements files with missing and mixed packages", func() {
			GinkgoT().Chdir(GinkgoT().TempDir())
			Expect(os.WriteFile("missing.txt", []byte("# comment\nnot-there-a>=1.0\nnot-there-b\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile("mixed.txt", []byte("--index-url https://pypi.org/simple\nMy_Pkg[socks]>=1.0 # inline\nabsent-pkg\n"), 0o600)).To(Succeed())

			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"my-pkg","version":"1.2.0"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "all-missing"}, Requirements: "missing.txt"}).
				Item(main.PipItem{PackagesItem: sdk.PackagesItem{ID: "partial"}, Requirements: "mixed.txt"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "all-missing", Status: sdk.StatusNotInstalled},
				{
					Item:    "partial",
					Status:  sdk.StatusRemoved,
					Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: "My_Pkg"}},
				},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
				{Args: []string{"uninstall", "-y", "-r", "mixed.txt"}, ElevationRequested: true},
			}))
		})

		It("queries the same scope and interpreter as uninstall", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--user", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"click","version":"8.1.7"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandUninstall).
				Scope("user").
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--user", "--format=json"}, ElevationRequested: false},
				{Args: []string{"uninstall", "-y", "click"}, ElevationRequested: false},
			}))

			recorder.Reset()
			GinkgoT().Setenv("VIRTUAL_ENV", GinkgoT().TempDir())
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{Stdout: "[]"})
			venvReq := sdktest.NewRequest(sdk.CommandUninstall).
				Scope("user").
				Item(sdk.PackagesItem{ID: "click", Packages: []string{"click"}}).
				Build()
			resp, err = sdktest.RunProvider(context.Background(), main.NewPipPlugin(), venvReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: false},
			}))
		})

		It("fails without removing or guessing when pip list cannot be read", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				ExitCode: 1,
				Stderr:   "ERROR: broken pip\n",
			})

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUninstall, "requests"))
			Expect(err).To(MatchError(ContainSubstring("failed to list installed Python packages")))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
			}))
		})
	})

	Describe("upgrade and install truthfulness", func() {
		It("returns not_installed without installing when upgrading a missing package", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{Stdout: "[]"})

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), pipPkgReq(sdk.CommandUpgrade, "not-there-xyz"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "not-there-xyz", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
			}))
		})

		It("upgrades only installed packages in a mixed upgrade request", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"requests","version":"2.31.0"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandUpgrade).
				Item(sdk.PackagesItem{ID: "web", Packages: []string{"Requests", "missing-pkg"}}).
				Item(sdk.PackagesItem{ID: "absent", Packages: []string{"absent-pkg"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{
					Item:    "web",
					Status:  sdk.StatusUpgraded,
					Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: "Requests"}},
				},
				{Item: "absent", Status: sdk.StatusNotInstalled},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "pip"}, ElevationRequested: true},
				{Args: []string{"install", "--upgrade", "Requests"}, ElevationRequested: true},
			}))
		})

		It("returns already_installed without changes when installing something already present", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"my-pkg","version":"1.5.0"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "present", Packages: []string{"My_Pkg==1.5.0"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "present", Status: sdk.StatusAlreadyInstalled},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
			}))
		})

		It("reports only newly installed packages in Changes for a multi-package item", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "pip")
			recorder.Script("pip", []string{"list", "--format=json"}, sdktest.Response{
				Stdout: `[{"name":"requests","version":"2.32.0"}]`,
			})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "tools", Packages: []string{"requests", "click"}}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), main.NewPipPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{
					Item:    "tools",
					Status:  sdk.StatusInstalled,
					Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: "click"}},
				},
			}))
			Expect(recorder.Calls("pip")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--format=json"}, ElevationRequested: true},
				{Args: []string{"install", "click"}, ElevationRequested: true},
			}))
		})
	})
})
