package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestYay(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Yay suite") }

type nativeContract struct {
	name, command string
	items         []sdk.PackagesItem
	argv          []string
	builds        bool
	stdout        string
}

func pkgItems(pkgs ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(pkgs))
	for _, pkg := range pkgs {
		items = append(items, sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return items
}

func buildReq(command string, items ...sdk.PackagesItem) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

var nativeContracts = []nativeContract{
	{"install", sdk.CommandInstall, pkgItems("aur/example-bin", "other+pkg"), []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "aur/example-bin", "other+pkg"}, true, ""},
	{"uninstall", sdk.CommandUninstall, pkgItems("example", "other"), []string{"-R", "--noconfirm", "example", "other"}, false, ""},
	{"full upgrade", sdk.CommandUpgrade, nil, []string{"-Syu", "--noconfirm"}, true, ""},
	{"update", "update", nil, []string{"-Syu", "--noconfirm"}, true, ""},
	{"search", "search", pkgItems("development tools", "editor"), []string{"-Ss", "development tools", "editor"}, false, ""},
	{"list", sdk.CommandList, nil, []string{"-Q"}, false, ""},
	{"is-installed", sdk.CommandIsInstalled, pkgItems("example", "other"), []string{"-Qq"}, false, "example\nother\n"},
}

func nativeEntries() []TableEntry {
	entries := make([]TableEntry, 0, len(nativeContracts))
	for _, contract := range nativeContracts {
		entries = append(entries, Entry(contract.name, contract.command, contract.items, contract.argv, contract.builds, contract.stdout))
	}
	return entries
}

var _ = Describe("Native yay operations", func() {
	var recorder *sdktest.Recorder
	var plugin *YayPlugin
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "yay", "git", "pacman")
		plugin = NewYayPlugin()
	})

	It("exposes protocol v2 manifest fields and declares every supported operation as user scope", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-yay"))
		Expect(info.Provides).To(Equal([]string{"yay"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		// requires names DevEx catalog apps that install a provider's own tool
		// (#862). git and base-devel are native build packages that the
		// install command checks for itself.
		Expect(info.Requires).To(BeEmpty())
		Expect(info.SupportsDescribe).To(BeTrue())

		commands := info.Commands
		Expect(commands).To(HaveLen(8))
		for _, command := range commands {
			Expect(command.Privilege).NotTo(BeNil())
			Expect(command.Privilege.Scope).To(Equal(sdk.ScopeUser))
		}
		Expect(commands).To(ContainElement(HaveField("Name", sdk.CommandIsInstalled)))
	})

	DescribeTable("uses native argv without elevating yay",
		func(command string, items []sdk.PackagesItem, expected []string, builds bool, stdout string) {
			if stdout != "" {
				recorder.Script("yay", expected, sdktest.Response{Stdout: stdout})
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{{Args: expected}}))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
			if builds {
				Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{Args: []string{"-Q", "base-devel"}}}))
			} else {
				Expect(recorder.Calls("pacman")).To(BeEmpty())
			}
			if len(items) > 0 && command != "search" {
				Expect(resp.Results).To(HaveLen(len(items)))
			}
		},
		nativeEntries(),
	)

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("development tools", "editor")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "development tools", Status: sdk.StatusInstalled},
			{Item: "editor", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{{Args: []string{"-Ss", "development tools", "editor"}}}))
	})

	DescribeTable("uses -Su without refreshing sync databases when running offline",
		func(command string) {
			GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
			req := sdktest.NewRequest(command).Options(sdk.RequestOptions{Offline: true}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "yay", Status: sdk.StatusUpgraded}}))
			Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{
				{Args: []string{"-Su", "--noconfirm", "--sudoflags=-n", "--sudoloop=false"}},
			}))
		},
		Entry("upgrade", sdk.CommandUpgrade),
		Entry("update", "update"),
	)

	It("covers every advertised command in the native argv contracts", func() {
		covered := append(make([]string, 0, 1+len(nativeContracts)), sdk.CommandEnsureInstalled)
		for _, contract := range nativeContracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	It("batches multiple items into one yay install call with one result per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "a", Packages: []string{"aur/a"}},
				sdk.PackagesItem{ID: "bundle", Packages: []string{"aur/b", "aur/c"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Changes).To(HaveLen(2))
		Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{{
			Args: []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "aur/a", "aur/b", "aur/c"},
		}}))
	})

	It("reports installed and not_installed per item with exit 0 for is-installed", func() {
		recorder.Script("yay", []string{"-Qq"}, sdktest.Response{Stdout: "example\n"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("example", "missing")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "example", Status: sdk.StatusInstalled},
			{Item: "missing", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
	})

	Describe("version relations", func() {
		// tree 2.3.2-1 on Arch. -T prints an unmet dependency and exits 127.
		BeforeEach(func() {
			recorder.Script("yay", []string{"-Qq"}, sdktest.Response{Stdout: "tree\n"})
			recorder.Script("yay", []string{"-T", "tree>=1.0"}, sdktest.Response{})
			recorder.Script("yay", []string{"-T", "tree>=99"}, sdktest.Response{ExitCode: 127, Stdout: "tree>=99\n"})
		})

		It("compares the installed version", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("tree>=1.0", "tree>=99", "nosuch>=1.0")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "tree>=1.0", Status: sdk.StatusInstalled},
				{Item: "tree>=99", Status: sdk.StatusNotInstalled},
				{Item: "nosuch>=1.0", Status: sdk.StatusNotInstalled},
			}))
		})

		It("ignores the repository, which only selects where to install from", func() {
			recorder.Script("yay", []string{"-T", "tree"}, sdktest.Response{})
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("aur/tree", "aur/tree>=1.0", "aur/tree>=99", "aur/nosuch")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "aur/tree", Status: sdk.StatusInstalled},
				{Item: "aur/tree>=1.0", Status: sdk.StatusInstalled},
				{Item: "aur/tree>=99", Status: sdk.StatusNotInstalled},
				{Item: "aur/nosuch", Status: sdk.StatusNotInstalled},
			}))

			_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUninstall, pkgItems("aur/tree")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("yay")).To(ContainElement(HaveField("Args", []string{"-R", "--noconfirm", "tree"})))
		})

		It("installs only what the installed version does not meet", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("tree>=1.0", "tree>=99")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(ConsistOf(
				And(HaveField("Item", "tree>=1.0"), HaveField("Status", sdk.StatusAlreadyInstalled)),
				And(HaveField("Item", "tree>=99"), HaveField("Status", sdk.StatusInstalled)),
			))
		})

		It("returns a failed comparison as an error, not as absence", func() {
			recorder.Script("yay", []string{"-T", "tree>=2"}, sdktest.Response{ExitCode: 1, Stderr: "error: bad usage\n"})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("tree>=2")...))
			Expect(err).To(MatchError(ContainSubstring("version check for tree>=2")))
		})

		It("removes the package by name", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUninstall, pkgItems("tree>=1.0")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("yay")).To(ContainElement(HaveField("Args", []string{"-R", "--noconfirm", "tree"})))
		})

		It("keeps a package whose version does not match", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUninstall, pkgItems("tree>=99")...))
			Expect(err).To(MatchError(ContainSubstring("no installed package matches")))
			Expect(recorder.Calls("yay")).NotTo(ContainElement(HaveField("Args", ContainElement("-R"))))
		})
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("yay", []string{"-Qq"}, sdktest.Response{Stdout: "example\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("example", "aur/new")...))
		Expect(err).NotTo(HaveOccurred())
		resEx, ok := resp.ResultFor("example")
		Expect(ok).To(BeTrue())
		Expect(resEx.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resNew, ok := resp.ResultFor("aur/new")
		Expect(ok).To(BeTrue())
		Expect(resNew.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("yay")).To(ContainElement(sdktest.Call{
			Args: []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "aur/new"},
		}))
	})

	It("honors dry_run without running yay or pacman", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "a", Packages: []string{"a"}}, sdk.PackagesItem{ID: "b", Packages: []string{"b"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("yay")).To(BeEmpty())
		Expect(recorder.Calls("pacman")).To(BeEmpty())
	})

	DescribeTable("describes package-changing commands with system scope without calling yay",
		func(command string, items []sdk.PackagesItem, expectedTarget string) {
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Target).To(Equal(expectedTarget))
			Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
			Expect(recorder.Calls("yay")).To(BeEmpty())
		},
		Entry("install", sdk.CommandInstall, pkgItems("aur/example"), "aur/example"),
		Entry("ensure-installed", sdk.CommandEnsureInstalled, pkgItems("aur/example"), "aur/example"),
		Entry("uninstall", sdk.CommandUninstall, pkgItems("example"), "example"),
		Entry("upgrade", sdk.CommandUpgrade, nil, "yay"),
		Entry("update", "update", nil, "yay"),
	)

	DescribeTable("never lets yay ask for a password in unattended package changes and leaves queries alone",
		func(command string, items []sdk.PackagesItem, expected []string, stdout string) {
			if stdout != "" {
				recorder.Script("yay", expected, sdktest.Response{Stdout: stdout})
			}
			req := sdktest.NewRequest(command).Unattended(true)
			for _, item := range items {
				req.Item(item)
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, req.Build())
			Expect(err).To(Succeed())
			Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{{Args: expected}}))
		},
		Entry("install", sdk.CommandInstall, pkgItems("aur/example-bin"), []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "--sudoflags=-n", "--sudoloop=false", "aur/example-bin"}, ""),
		Entry("uninstall", sdk.CommandUninstall, pkgItems("example"), []string{"-R", "--noconfirm", "--sudoflags=-n", "--sudoloop=false", "example"}, ""),
		Entry("upgrade", sdk.CommandUpgrade, nil, []string{"-Syu", "--noconfirm", "--sudoflags=-n", "--sudoloop=false"}, ""),
		Entry("update", "update", nil, []string{"-Syu", "--noconfirm", "--sudoflags=-n", "--sudoloop=false"}, ""),
		Entry("search", "search", pkgItems("editor"), []string{"-Ss", "editor"}, ""),
		Entry("list", sdk.CommandList, nil, []string{"-Q"}, ""),
		Entry("is-installed", sdk.CommandIsInstalled, pkgItems("example"), []string{"-Qq"}, "example\n"),
	)

	It("never lets yay ask for a password in unattended ensure-installed", func() {
		recorder.Script("yay", []string{"-Qq"}, sdktest.Response{Stdout: ""})
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Unattended(true).
			Item(sdk.PackagesItem{ID: "aur/new", Packages: []string{"aur/new"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(Succeed())
		Expect(recorder.Calls("yay")).To(Equal([]sdktest.Call{
			{Args: []string{"-Qq"}},
			{Args: []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "--sudoflags=-n", "--sudoloop=false", "aur/new"}},
		}))
	})

	DescribeTable("rejects missing operands and raw flags before running commands",
		func(command string, items []sdk.PackagesItem) {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).NotTo(Succeed())
			Expect(recorder.Calls("yay")).To(BeEmpty())
			Expect(recorder.Calls("pacman")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("empty install", sdk.CommandInstall, nil),
		Entry("empty uninstall", sdk.CommandUninstall, nil),
		Entry("empty search", "search", nil),
		Entry("empty query", sdk.CommandIsInstalled, nil),
		Entry("blank name", sdk.CommandInstall, pkgItems(" ")),
		Entry("elevation option", sdk.CommandInstall, pkgItems("--sudo=custom")),
		Entry("query option", sdk.CommandIsInstalled, pkgItems("--help")),
		Entry("search option", "search", pkgItems("--help")),
		Entry("partial update", "update", pkgItems("-Sy")),
		Entry("partial upgrade", sdk.CommandUpgrade, pkgItems("example")),
		Entry("list option", sdk.CommandList, pkgItems("-S")),
		Entry("unknown operation", "unknown", nil),
	)

	DescribeTable("preserves native failure status",
		func(command string, items []sdk.PackagesItem, native []string) {
			recorder.Script("yay", native, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(command, items...), nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("sudo access"))
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("install", sdk.CommandInstall, pkgItems("example"), []string{"-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "example"}),
		Entry("uninstall", sdk.CommandUninstall, pkgItems("example"), []string{"-R", "--noconfirm", "example"}),
		Entry("upgrade", sdk.CommandUpgrade, nil, []string{"-Syu", "--noconfirm"}),
		Entry("update", "update", nil, []string{"-Syu", "--noconfirm"}),
		Entry("search", "search", pkgItems("example"), []string{"-Ss", "example"}),
		Entry("list", sdk.CommandList, nil, []string{"-Q"}),
		Entry("is-installed query failure", sdk.CommandIsInstalled, pkgItems("example"), []string{"-Qq"}),
	)

	It("returns guidance when yay is absent rather than exiting the process", func() {
		path, err := exec.LookPath("yay")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(path)).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandList))
		Expect(err).To(MatchError(ContainSubstring("install yay from a trusted Arch source as a regular user")))
		Expect(recorder.Calls("yay")).To(BeEmpty())
	})

	DescribeTable("requires git for AUR installs and upgrades",
		func(command string, items []sdk.PackagesItem) {
			path, err := exec.LookPath("git")
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Remove(path)).To(Succeed())
			_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(MatchError(ContainSubstring("sudo pacman -S --needed git base-devel")))
			Expect(recorder.Calls("yay")).To(BeEmpty())
			Expect(recorder.Calls("pacman")).To(BeEmpty())
		},
		Entry("install", sdk.CommandInstall, pkgItems("example")),
		Entry("upgrade", sdk.CommandUpgrade, nil),
		Entry("update", "update", nil),
	)

	DescribeTable("reports missing base-devel without starting a build",
		func(command string, items []sdk.PackagesItem) {
			recorder.Script("pacman", []string{"-Q", "base-devel"}, sdktest.Response{ExitCode: 1})
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(command, items...), nil)
			Expect(err).To(MatchError(ContainSubstring("sudo pacman -S --needed git base-devel")))
			Expect(sdk.ExitStatus(err)).To(Equal(1))
			Expect(recorder.Calls("yay")).To(BeEmpty())
		},
		Entry("install", sdk.CommandInstall, pkgItems("example")),
		Entry("upgrade", sdk.CommandUpgrade, nil),
		Entry("update", "update", nil),
	)

	It("does not require build prerequisites for queries or removal", func() {
		for _, name := range []string{"git", "pacman"} {
			path, err := exec.LookPath(name)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Remove(path)).To(Succeed())
		}
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandList))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUninstall, pkgItems("example")...))
		Expect(err).To(Succeed())
	})

	It("preserves cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := plugin.ExecuteRequest(ctx, buildReq("search", pkgItems("example")...), nil)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(recorder.Calls("yay")).To(BeEmpty())
	})

	Context("when DevEx starts elevated", func() {
		var home string
		BeforeEach(func() {
			home = GinkgoT().TempDir()
			GinkgoT().Setenv("SUDO_USER", "builder")
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: true,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: GinkgoT().TempDir()}, nil
					},
					LookupUser: func(name string) (*user.User, error) {
						if name != "builder" {
							return nil, errors.New("unknown invoking account")
						}
						return &user.User{Username: "builder", Uid: "1001", Gid: "1001", HomeDir: home}, nil
					},
					Getenv: os.Getenv,
				}
			}
		})

		It("switches both prerequisite queries and yay to the invoking account and home", func() {
			prefix := []string{"-n", "-H", "-u", "builder", "--", "env", "HOME=" + home, "USER=builder", "LOGNAME=builder"}
			prerequisite := append(append([]string{}, prefix...), "pacman", "-Q", "base-devel")
			install := append(append([]string{}, prefix...), "yay", "-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None", "example")
			recorder.Script("sudo", prerequisite, sdktest.Response{})
			recorder.Script("sudo", install, sdktest.Response{})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("example")...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: prerequisite}, {Args: install}}))
			Expect(recorder.Calls("yay")).To(BeEmpty())
		})

		It("preserves a rejected identity switch without falling back to root", func() {
			args := []string{"-n", "-H", "-u", "builder", "--", "env", "HOME=" + home, "USER=builder", "LOGNAME=builder", "yay", "-Q"}
			recorder.Script("sudo", args, sdktest.Response{ExitCode: 77, Stderr: "sudo: denied\n"})
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(sdk.CommandList), nil)
			Expect(err).To(HaveOccurred())
			Expect(sdk.ExitStatus(err)).To(Equal(77))
			Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: args}}))
			Expect(recorder.Calls("yay")).To(BeEmpty())
		})

		It("requires an adapter when sudo cannot switch identity", func() {
			sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(sdk.CommandList), nil)
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue())
			Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
			Expect(recorder.Calls("yay")).To(BeEmpty())
		})

		DescribeTable("rejects every operation when no invoking non-root account is available",
			func(command string, items []sdk.PackagesItem) {
				GinkgoT().Setenv("SUDO_USER", "")
				_, err := plugin.ExecuteRequest(context.Background(), buildReq(command, items...), nil)
				var auth *sdk.AuthorizationError
				Expect(errors.As(err, &auth)).To(BeTrue())
				Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
				Expect(err.Error()).To(ContainSubstring("yay must never run as root"))
				Expect(recorder.Calls("yay")).To(BeEmpty())
				Expect(recorder.Calls("pacman")).To(BeEmpty())
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			},
			Entry("install", sdk.CommandInstall, pkgItems("example")),
			Entry("uninstall", sdk.CommandUninstall, pkgItems("example")),
			Entry("upgrade", sdk.CommandUpgrade, nil),
			Entry("update", "update", nil),
			Entry("search", "search", pkgItems("example")),
			Entry("list", sdk.CommandList, nil),
			Entry("is-installed", sdk.CommandIsInstalled, pkgItems("example")),
		)

		It("preserves identity resolution failures", func() {
			GinkgoT().Setenv("SUDO_USER", "unknown")
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandList))
			Expect(err).To(MatchError(ContainSubstring("resolve intended user")))
			Expect(recorder.Calls("yay")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	})
})
