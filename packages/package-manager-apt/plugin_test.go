package main_test

import (
	"context"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func TestAPTPlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "APT Plugin Suite")
}

func runPkgRequest(plugin *main.APTInstaller, command string, pkgs ...string) (sdk.Response, error) {
	builder := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		builder.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return sdktest.RunProvider(context.Background(), plugin, builder.Build())
}

var _ = Describe("APT Package Manager", func() {
	var plugin *main.APTInstaller

	BeforeEach(func() {
		plugin = main.NewAPTPlugin()
		// Specs without a Recorder would otherwise lock the user's real state file.
		plugin.SetOwnershipPath(filepath.Join(GinkgoT().TempDir(), "ownership.json"))
	})

	Describe("Manifest and Protocol v2", func() {
		It("exposes protocol v2 manifest fields", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Name).To(Equal("package-manager-apt"))
			Expect(info.Provides).To(Equal([]string{"apt"}))
			Expect(info.Roles).To(Equal([]string{"system-packages"}))
			Expect(info.SupportsDescribe).To(BeTrue())
		})

		It("refuses requests with a mismatched api_version", func() {
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				APIVersion(sdk.APIVersion + 1).
				Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("API version"))
		})

		It("returns a schema response for the built-in schema command", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).NotTo(BeEmpty())
		})

		It("describes install, uninstall, and add-repository without running apt", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "curl", Packages: []string{"curl"}},
				).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.Actions).To(HaveLen(2))
			Expect(desc.Actions[0].Target).To(Equal("git"))
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))

			desc, err = sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Target).To(Equal("git"))

			Expect(recorder.Calls("apt")).To(BeEmpty())
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		It("supports dry_run for install and uninstall without mutating the system", func() {
			plugin.SetListsDir(GinkgoT().TempDir())
			recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "ripgrep", Packages: []string{"ripgrep"}},
				).
				DryRun(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
			Expect(recorder.Calls("apt")).To(BeEmpty())
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})

		It("installs several batched items in a single apt-get transaction", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "dpkg-query")
			plugin.SetListsDir(GinkgoT().TempDir())
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t1:2.43.0-1\n"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "curl"}, sdktest.Response{Stdout: "install ok installed\t8.5.0-2\n"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "jq"}, sdktest.Response{Stdout: "install ok installed\t1.7.1-3\n"})

			req := sdktest.NewRequest(sdk.CommandInstall).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "net-tools", Packages: []string{"curl", "jq"}},
				).
				Unattended(true).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("git"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[1].Item).To(Equal("net-tools"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[1].Changes).To(HaveLen(2))
			// A single-package item carries its version; a group keeps one per package.
			Expect(resp.Results[0].Version).To(Equal("1:2.43.0-1"))
			Expect(resp.Results[1].Version).To(BeEmpty())
			Expect(resp.Results[1].Changes).To(HaveEach(HaveField("Version", Not(BeEmpty()))))

			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "git", "curl", "jq"}, ElevationRequested: true},
			}))
		})

		It("reports already_installed and installs only missing items in ensure-installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache", "dpkg-query")
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "ripgrep"}, sdktest.Response{ExitCode: 1})
			recorder.Script("apt-cache", []string{"policy", "ripgrep"}, sdktest.Response{Stdout: "Candidate: 14.0\n"})

			req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "ripgrep", Packages: []string{"ripgrep"}},
				).
				Unattended(true).
				DryRun(true).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			resGit, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
			resRG, ok := resp.ResultFor("ripgrep")
			Expect(ok).To(BeTrue())
			Expect(resRG.Status).To(Equal(sdk.StatusPlanned))
		})
	})

	Describe("Execute", func() {
		Context("with invalid commands", func() {
			It("should return error for unknown command", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("invalid-command").Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("unknown command"))
			})
		})
	})

	Describe("Command Validation", func() {
		Context("install command", func() {
			It("should reject empty package list", func() {
				_, err := runPkgRequest(plugin, sdk.CommandInstall)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no packages specified"))
			})

			It("should reject packages with dangerous characters", func() {
				_, err := runPkgRequest(plugin, sdk.CommandInstall, "test;rm -rf /")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid characters"))
			})

			It("should reject empty package names", func() {
				_, err := runPkgRequest(plugin, sdk.CommandInstall, "")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("package name cannot be empty"))
			})

			It("should reject excessively long package names", func() {
				longName := make([]byte, 200)
				for i := range longName {
					longName[i] = 'a'
				}
				_, err := runPkgRequest(plugin, sdk.CommandInstall, string(longName))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("package name too long"))
			})
		})

		Context("uninstall command", func() {
			It("should reject empty package list", func() {
				_, err := runPkgRequest(plugin, sdk.CommandUninstall)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no packages specified"))
			})

			It("should reject packages with dangerous characters", func() {
				_, err := runPkgRequest(plugin, sdk.CommandUninstall, "test;rm -rf /")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid characters"))
			})
		})

		Context("is-installed command", func() {
			It("should reject empty package list", func() {
				_, err := runPkgRequest(plugin, sdk.CommandIsInstalled)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no packages specified"))
			})

			It("should reject packages with dangerous characters", func() {
				_, err := runPkgRequest(plugin, sdk.CommandIsInstalled, "test;rm -rf /")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid characters"))
			})
		})

		Context("info command", func() {
			It("should reject empty package name", func() {
				_, err := runPkgRequest(plugin, "info")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("no package specified"))
			})

			It("should reject packages with dangerous characters", func() {
				_, err := runPkgRequest(plugin, "info", "test;rm -rf /")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid characters"))
			})
		})

		Context("add-repository command", func() {
			BeforeEach(func() {
				// The plugin looks for apt before validating sources, and not every test host has it.
				sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
			})

			It("allows no sources and applies the refresh rule", func() {
				listsDir := GinkgoT().TempDir()
				plugin.SetListsDir(listsDir)
				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").Unattended(true).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(string(resp.Results[0].Data)).To(Equal(`{"lists":"refreshed"}`))
			})

			It("should reject incomplete source fields", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
					Item(main.APTItem{
						Sources: []main.APTSource{{Name: "test", KeyURL: "https://example.com/key.gpg"}},
					}).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("repository validation failed"))
			})

			It("should validate source URIs with malicious content", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
					Item(main.APTItem{
						Sources: []main.APTSource{{
							Name:           "test",
							URI:            "https://example.com/repo; rm -rf /",
							Suites:         []string{"stable"},
							Components:     []string{"main"},
							KeyURL:         "https://example.com/key.gpg",
							KeyFingerprint: "7F38BBB59D064DBCB3D84D725612B36462313325",
						}},
					}).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid characters"))
			})
		})

		Context("remove-repository command", func() {
			BeforeEach(func() {
				// The plugin looks for apt before validating sources, and not every test host has it.
				sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
			})

			It("should reject insufficient arguments", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("remove-repository requires"))
			})

			It("should reject invalid source names", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
					Item(main.APTItem{
						Sources: []main.APTSource{{Name: "../etc/passwd"}},
					}).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("plain file-name token"))
			})
		})
	})

	Describe("Security Features", func() {
		Context("Package Name Validation", func() {
			dangerousPackageNames := []string{
				"git;rm -rf /",
				"git|evil_command",
				"git&malicious",
				"git$(whoami)",
				"git`whoami`",
				"git(test)",
				"git{test}",
				"git[test]",
				"git<file",
				"git>file",
				"git*",
				"git?",
				"git~test",
				"git test",
				"git\ttest",
				"git\ntest",
			}

			for _, dangerous := range dangerousPackageNames {
				func(pkg string) {
					It("should reject package name with dangerous characters: "+pkg, func() {
						_, err := runPkgRequest(plugin, sdk.CommandInstall, pkg)
						Expect(err).To(HaveOccurred())
						Expect(err.Error()).To(ContainSubstring("invalid characters"))
					})
				}(dangerous)
			}
		})

		Context("Deb822 Source Validation", func() {
			BeforeEach(func() {
				// The plugin looks for apt before validating sources, and not every test host has it.
				sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
			})

			maliciousURIs := []string{
				"https://example.com/repo; rm -rf /",
				"https://example.com/repo | evil_command",
				"https://example.com/repo && malicious_command",
				"https://example.com/repo $(whoami)",
				"https://example.com/repo `whoami`",
				"https://example.com/repo\nTypes: deb-src",
			}

			for _, malicious := range maliciousURIs {
				func(uri string) {
					It("should reject source URI with injection attempt: "+uri, func() {
						_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
							Item(main.APTItem{
								Sources: []main.APTSource{{
									Name:           "test",
									URI:            uri,
									Suites:         []string{"stable"},
									Components:     []string{"main"},
									KeyURL:         "https://example.com/key.gpg",
									KeyFingerprint: "7F38BBB59D064DBCB3D84D725612B36462313325",
								}},
							}).Build())
						Expect(err).To(HaveOccurred())
						Expect(err.Error()).To(ContainSubstring("invalid characters"))
					})
				}(malicious)
			}

			It("should reject source URI with unsupported scheme", func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
					Item(main.APTItem{
						Sources: []main.APTSource{{
							Name:           "test",
							URI:            "ftp://example.com/repo",
							Suites:         []string{"stable"},
							KeyURL:         "https://example.com/key.gpg",
							KeyFingerprint: "7F38BBB59D064DBCB3D84D725612B36462313325",
						}},
					}).Build())
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("must use http or https"))
			})
		})
	})
})
