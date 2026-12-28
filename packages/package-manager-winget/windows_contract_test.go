//go:build windows

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type winCallRecord struct {
	Args []string `json:"args"`
}

type winScriptedResponse struct {
	Args     []string `json:"args"`
	ExitCode uint32   `json:"exit_code"`
	Stdout   string   `json:"stdout,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
}

type winContract struct {
	name       string
	command    string
	scope      string
	items      []sdk.PackagesItem
	nativeArgv [][]string
	elevated   bool
}

var (
	winAgree   = []string{"--accept-source-agreements", "--disable-interactivity"}
	winChange  = []string{"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity"}
	winRemoval = []string{"--silent", "--accept-source-agreements", "--disable-interactivity"}
)

func winArgv(parts ...[]string) []string {
	var out []string
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func winPkgItems(ids ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, sdk.PackagesItem{ID: id, Packages: []string{id}})
	}
	return items
}

func winBuildReq(command, scope string, items ...sdk.PackagesItem) sdk.Request {
	b := sdktest.NewRequest(command)
	if scope != "" {
		b.Scope(scope)
	}
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

var winContracts = []winContract{
	{name: "install", command: sdk.CommandInstall, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Git.Git", "--exact"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "install of several packages", command: sdk.CommandInstall, items: winPkgItems("Git.Git", "sharkdp.bat"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Git.Git", "--exact"}, winChange, []string{"--no-upgrade"}),
		winArgv([]string{"install", "--id", "sharkdp.bat", "--exact"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "user-scope install", command: sdk.CommandInstall, scope: "user", items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Git.Git", "--exact"}, winChange, []string{"--no-upgrade", "--scope", "user"}),
	}},
	{name: "machine-scope install", command: sdk.CommandInstall, scope: "machine", items: winPkgItems("Docker.DockerDesktop"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Docker.DockerDesktop", "--exact"}, winChange, []string{"--no-upgrade", "--scope", "machine"}),
	}},
	{name: "Store install", command: sdk.CommandInstall, items: winPkgItems("9NBLGGH4NNS1"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "9NBLGGH4NNS1", "--exact"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "uninstall", command: sdk.CommandUninstall, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval),
	}},
	{name: "machine-scope uninstall", command: sdk.CommandUninstall, scope: "machine", items: winPkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval, []string{"--scope", "machine"}),
	}},
	{name: "upgrade", command: sdk.CommandUpgrade, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"upgrade", "--id", "Git.Git", "--exact"}, winChange),
	}},
	{name: "machine-scope upgrade", command: sdk.CommandUpgrade, scope: "machine", items: winPkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"upgrade", "--id", "Git.Git", "--exact"}, winChange, []string{"--scope", "machine"}),
	}},
	{name: "update", command: "update", nativeArgv: [][]string{{"source", "update", "--disable-interactivity"}}},
	{name: "search", command: "search", items: winPkgItems("visual", "studio"), nativeArgv: [][]string{
		winArgv([]string{"search", "--query", "visual studio"}, winAgree),
	}},
	{name: "list", command: sdk.CommandList, nativeArgv: [][]string{winArgv([]string{"list"}, winAgree)}},
	{name: "is-installed", command: sdk.CommandIsInstalled, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"list", "--id", "Git.Git", "--exact"}, winAgree),
	}},
	{name: "machine-scope is-installed", command: sdk.CommandIsInstalled, scope: "machine", items: winPkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"list", "--id", "Git.Git", "--exact", "--scope", "machine"}, winAgree),
	}},
}

var _ = Describe("Windows winget recorder contracts", Ordered, func() {
	var (
		fakeBinDir       string
		pluginBinDir     string
		logPath          string
		responsesPath    string
		responses        []winScriptedResponse
		elevated         bool
		originalResolver func() sdk.PrivilegeResolver
		plugin           *main.WingetPlugin
	)

	BeforeAll(func() {
		buildRoot, err := os.MkdirTemp("", "devex-winget-win-contracts-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(buildRoot) })

		fakeBinDir = filepath.Join(buildRoot, "bin")
		pluginBinDir = filepath.Join(buildRoot, "plugins")
		Expect(os.MkdirAll(fakeBinDir, 0o700)).To(Succeed())
		Expect(os.MkdirAll(pluginBinDir, 0o700)).To(Succeed())

		fakeExe := filepath.Join(fakeBinDir, "winget.exe")
		buildFake := exec.Command("go", "build", "-o", fakeExe, "./testdata/fakewinget")
		out, err := buildFake.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "build fakewinget: %s", string(out))

		pluginExe := filepath.Join(pluginBinDir, "devex-plugin-package-manager-winget.exe")
		buildPlugin := exec.Command("go", "build", "-o", pluginExe, ".")
		out, err = buildPlugin.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "build winget plugin: %s", string(out))
	})

	BeforeEach(func() {
		elevated = false
		responses = nil
		workDir := GinkgoT().TempDir()
		logPath = filepath.Join(workDir, "winget.calls.jsonl")
		responsesPath = filepath.Join(workDir, "winget.responses.json")

		GinkgoT().Setenv("PATH", fakeBinDir)
		GinkgoT().Setenv("DEVEX_FAKE_WINGET_LOG", logPath)
		GinkgoT().Setenv("DEVEX_FAKE_WINGET_RESPONSES", responsesPath)
		GinkgoT().Setenv(sdk.UnattendedEnv, "")
		GinkgoT().Setenv("CI", "")

		originalResolver = sdk.NewPrivilegeResolver
		originalAdapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = originalResolver
			sdk.DefaultPrivilegeAdapter = originalAdapter
		})

		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    elevated,
				CurrentUser: user.Current,
				LookupUser:  user.Lookup,
				Getenv:      os.Getenv,
			}
		}
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) {
			return elevated, nil
		})

		plugin = main.NewWingetPlugin()
	})

	script := func(args []string, exitCode uint32, stdout, stderr string) {
		GinkgoHelper()
		responses = append(responses, winScriptedResponse{
			Args:     args,
			ExitCode: exitCode,
			Stdout:   stdout,
			Stderr:   stderr,
		})
		data, err := json.Marshal(responses)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(responsesPath, data, 0o600)).To(Succeed())
	}

	calls := func() [][]string {
		GinkgoHelper()
		data, err := os.ReadFile(logPath)
		if os.IsNotExist(err) {
			return nil
		}
		Expect(err).NotTo(HaveOccurred())
		var recorded [][]string
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			var rec winCallRecord
			Expect(json.Unmarshal(scanner.Bytes(), &rec)).To(Succeed())
			recorded = append(recorded, rec.Args)
		}
		Expect(scanner.Err()).NotTo(HaveOccurred())
		return recorded
	}

	It("maps winget catalog scope to machine before comparing flags and selecting launch privilege", func() {
		elevated = true
		req := winBuildReq(sdk.CommandInstall, "system", sdk.PackagesItem{ID: "Google.Chrome", Packages: []string{"Google.Chrome"}, Options: map[string]any{"scope": "machine"}})
		Expect(sdk.PluginOperationPrivilege(plugin.Info(), req).Scope).To(Equal(sdk.ScopeSystem))
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls()).To(Equal([][]string{winArgv([]string{"install", "--id", "Google.Chrome", "--exact"}, winChange, []string{"--no-upgrade", "--scope", "machine"})}))
	})
	It("checks machine scope from a regular terminal without changing install privileges", func() {
		req := winBuildReq(sdk.CommandIsInstalled, "system", winPkgItems("Google.Chrome")...)
		Expect(sdk.PluginOperationPrivilege(plugin.Info(), req).Scope).To(Equal(sdk.ScopeUser))
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls()).To(Equal([][]string{winArgv([]string{"list", "--id", "Google.Chrome", "--exact", "--scope", "machine"}, winAgree)}))
	})
	It("covers every advertised command and exposes scope-aware launch privileges", func() {
		info := plugin.Info()
		covered := map[string]bool{sdk.CommandEnsureInstalled: true}
		for _, contract := range winContracts {
			covered[contract.command] = true
		}
		names := make([]string, 0, len(info.Commands))
		for _, cmd := range info.Commands {
			names = append(names, cmd.Name)
			Expect(cmd.Privilege).NotTo(BeNil(), cmd.Name)
			Expect(cmd.Privilege.Scope).To(Equal(sdk.ScopeUser), cmd.Name)
		}
		for _, name := range names {
			Expect(covered[name]).To(BeTrue(), "missing contract for %s", name)
		}
		for _, cmd := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandUpgrade} {
			Expect(sdk.PluginOperationPrivilege(info, winBuildReq(cmd, "", winPkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeUser), cmd)
			Expect(sdk.PluginOperationPrivilege(info, winBuildReq(cmd, "user", winPkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeUser), cmd)
			Expect(sdk.PluginOperationPrivilege(info, winBuildReq(cmd, "machine", winPkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeSystem), cmd)
		}
	})

	for _, contract := range winContracts {
		It(fmt.Sprintf("honors exact native argv and Windows privilege policy for %s", contract.name), func() {
			elevated = contract.elevated
			_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(contract.command, contract.scope, contract.items...))
			Expect(err).To(Succeed())
			Expect(calls()).To(Equal(contract.nativeArgv))
		})

		if contract.command == sdk.CommandIsInstalled {
			It(fmt.Sprintf("filters %s from the opposite terminal", contract.name), func() {
				elevated = !contract.elevated
				_, err := sdktest.RunProvider(context.Background(), main.NewWingetPlugin(), winBuildReq(contract.command, contract.scope, contract.items...))
				Expect(err).NotTo(HaveOccurred())
				Expect(calls()).To(Equal(contract.nativeArgv))
			})
		} else {
			It(fmt.Sprintf("refuses %s when process elevation does not match scope", contract.name), func() {
				elevated = !contract.elevated
				_, err := plugin.ExecuteRequest(context.Background(), winBuildReq(contract.command, contract.scope, contract.items...), nil)
				var auth *sdk.AuthorizationError
				Expect(errors.As(err, &auth)).To(BeTrue(), "expected authorization error, got %v", err)
				Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
				Expect(calls()).To(BeEmpty())
			})

		}
		It(fmt.Sprintf("does not launch %s after cancellation", contract.name), func() {
			elevated = contract.elevated
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, winBuildReq(contract.command, contract.scope, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			Expect(calls()).To(BeEmpty())
		})
	}

	DescribeTable("rejects invalid identifiers and options before winget runs",
		func(req sdk.Request, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(calls()).To(BeEmpty())
		},
		Entry("install without identifiers", winBuildReq(sdk.CommandInstall, ""), "no package identifiers specified"),
		Entry("install with only a scope", winBuildReq(sdk.CommandInstall, "user"), "no package identifiers specified"),
		Entry("uninstall without identifiers", winBuildReq(sdk.CommandUninstall, ""), "no package identifiers specified"),
		Entry("upgrade without identifiers", winBuildReq(sdk.CommandUpgrade, ""), "no package identifiers specified"),
		Entry("is-installed without identifiers", winBuildReq(sdk.CommandIsInstalled, ""), "no package identifiers specified"),
		Entry("install by display name", winBuildReq(sdk.CommandInstall, "", winPkgItems("git")...), `invalid winget package identifier "git"`),
		Entry("install with a path", winBuildReq(sdk.CommandInstall, "", winPkgItems(`C:\tools\git.exe`)...), "invalid winget package identifier"),
		Entry("install with an empty segment", winBuildReq(sdk.CommandInstall, "", winPkgItems("Git..Git")...), "invalid winget package identifier"),
		Entry("install with a lowercase Store ID", winBuildReq(sdk.CommandInstall, "", winPkgItems("9nblggh4nns1")...), "invalid winget package identifier"),
		Entry("install with a native flag", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"force": true}}).Build(), `unsupported option "force"`),
		Entry("install with an invalid scope", winBuildReq(sdk.CommandInstall, "global", winPkgItems("Git.Git")...), `--scope must be user or machine, not "global"`),
		Entry("install with conflicting scopes", sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"scope": "machine"}}).Build(), "conflicting --scope values"),
		Entry("search without a term", winBuildReq("search", ""), "no search term specified"),
		Entry("search with an option", winBuildReq("search", "", winPkgItems("--id")...), "invalid search term"),
		Entry("update with arguments", winBuildReq("update", "", winPkgItems("Git.Git")...), "update takes no arguments"),
		Entry("list with arguments", winBuildReq(sdk.CommandList, "", winPkgItems("Git.Git")...), "list takes no arguments"),
	)

	Context("real 32-bit Windows HRESULT interpretation", func() {
		install := winArgv([]string{"install", "--id", "Git.Git", "--exact"}, winChange, []string{"--no-upgrade"})
		upgrade := winArgv([]string{"upgrade", "--id", "Git.Git", "--exact"}, winChange)
		remove := winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval)
		query := func(id string) []string { return winArgv([]string{"list", "--id", id, "--exact"}, winAgree) }

		It("treats PACKAGE_ALREADY_INSTALLED and INSTALL_ALREADY_INSTALLED as success", func() {
			script(install, 0x8A150061, "", "")
			_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandInstall, "", winPkgItems("Git.Git", "sharkdp.bat")...))
			Expect(err).To(Succeed())
			Expect(calls()).To(HaveLen(2))

			responses = nil
			script(install, 0x8A15010D, "", "")
			_, err = sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandInstall, "", winPkgItems("Git.Git")...))
			Expect(err).To(Succeed())
		})

		It("treats UPDATE_NOT_APPLICABLE as current on upgrade", func() {
			script(upgrade, 0x8A15002B, "", "")
			_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandUpgrade, "", winPkgItems("Git.Git")...))
			Expect(err).To(Succeed())
		})

		It("maps declined UAC (0x800704C7) to AuthorizationDenied with the real HRESULT", func() {
			script(install, 0x800704C7, "", "")
			_, err := plugin.ExecuteRequest(context.Background(), winBuildReq(sdk.CommandInstall, "", winPkgItems("Git.Git")...), nil)
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue(), "expected authorization error, got %v", err)
			Expect(auth.Kind).To(Equal(sdk.AuthorizationDenied))
			Expect(uint32(sdk.ExitStatus(err))).To(Equal(uint32(0x800704C7)))
		})

		DescribeTable("adds guidance while preserving real HRESULT exit status",
			func(command string, native []string, hr uint32, message string) {
				script(native, hr, "", "")
				_, err := plugin.ExecuteRequest(context.Background(), winBuildReq(command, "", winPkgItems("Git.Git")...), nil)
				Expect(err).To(MatchError(ContainSubstring(message)))
				Expect(uint32(sdk.ExitStatus(err))).To(Equal(hr))
			},
			Entry("unknown identifier on install", sdk.CommandInstall, install, uint32(0x8A150014), "no winget package has the identifier Git.Git"),
			Entry("absent package on uninstall", sdk.CommandUninstall, remove, uint32(0x8A150014), "Git.Git is not installed"),
			Entry("absent package on upgrade", sdk.CommandUpgrade, upgrade, uint32(0x8A150014), "Git.Git is not installed"),
			Entry("cancelled installer", sdk.CommandInstall, install, uint32(0x8A15010C), "possibly by a declined UAC prompt"),
			Entry("command requires admin", sdk.CommandUninstall, remove, uint32(0x8A150019), "requires administrator rights"),
			Entry("installer prohibits elevation", sdk.CommandInstall, install, uint32(0x8A150056), "cannot run from an elevated terminal"),
			Entry("admin context action prohibited", sdk.CommandInstall, install, uint32(0x8A15007D), "cannot run from an elevated terminal"),
			Entry("no applicable installer", sdk.CommandInstall, install, uint32(0x8A150010), "has no installer for this system"),
		)

		It("maps NO_APPLICATIONS_FOUND in is-installed to not_installed with exit 0", func() {
			script(query("sharkdp.bat"), 0x8A150014, "No installed package found.\n", "")
			resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "", winPkgItems("Git.Git", "sharkdp.bat")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(Equal([]string{"sharkdp.bat"}))
		})

		It("runs machine-scope is-installed from an elevated process and returns status", func() {
			elevated = true
			machineInstalled := winArgv([]string{"list", "--id", "Docker.DockerDesktop", "--exact", "--scope", "machine"}, winAgree)
			machineAbsent := winArgv([]string{"list", "--id", "Missing.Tool", "--exact", "--scope", "machine"}, winAgree)
			script(machineInstalled, 0, "Docker Desktop Docker.DockerDesktop 4.40.0\n", "")
			script(machineAbsent, 0x8A150014, "No installed package found.\n", "")

			resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "machine", winPkgItems("Docker.DockerDesktop")...))
			Expect(err).To(Succeed())
			Expect(resp.MissingItems()).To(BeEmpty())

			resp, err = sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "machine", winPkgItems("Missing.Tool")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(Equal([]string{"Missing.Tool"}))
			Expect(calls()).To(Equal([][]string{machineInstalled, machineAbsent}))
		})
	})

	Context("SDK executable launch privilege enforcement", func() {
		It("enforces per-scope launch privilege before starting the plugin binary", func() {
			manager := sdk.NewExecutableManager(pluginBinDir)
			var stdout, stderr bytes.Buffer
			opts := sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr}}

			// Machine scope from a non-elevated process fails before the plugin launches.
			elevated = false
			_, err := manager.Run(context.Background(), "package-manager-winget", winBuildReq(sdk.CommandInstall, "machine", winPkgItems("Docker.DockerDesktop")...), opts)
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue(), "expected authorization error, got %v", err)
			Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
			Expect(calls()).To(BeEmpty())

			// User scope from an elevated process fails before the plugin launches.
			elevated = true
			_, err = manager.Run(context.Background(), "package-manager-winget", winBuildReq(sdk.CommandInstall, "user", winPkgItems("Git.Git")...), opts)
			auth = nil
			Expect(errors.As(err, &auth)).To(BeTrue(), "expected authorization error, got %v", err)
			Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired))
			Expect(calls()).To(BeEmpty())

			hostElevated := sdk.NewPrivilegeResolver().Elevated
			if originalResolver != nil {
				hostElevated = originalResolver().Elevated
			}
			elevated = hostElevated
			if hostElevated {
				_, err = manager.Run(context.Background(), "package-manager-winget", winBuildReq(sdk.CommandInstall, "machine", winPkgItems("Docker.DockerDesktop")...), opts)
				Expect(err).To(Succeed())
				Expect(calls()).To(Equal([][]string{
					winArgv([]string{"install", "--id", "Docker.DockerDesktop", "--exact"}, winChange, []string{"--no-upgrade", "--scope", "machine"}),
				}))
			} else {
				_, err = manager.Run(context.Background(), "package-manager-winget", winBuildReq(sdk.CommandInstall, "user", winPkgItems("Git.Git")...), opts)
				Expect(err).To(Succeed())
				Expect(calls()).To(Equal([][]string{
					winArgv([]string{"install", "--id", "Git.Git", "--exact"}, winChange, []string{"--no-upgrade", "--scope", "user"}),
				}))
			}
		})
	})

	Context("unattended UAC prevention", func() {
		It("returns authorization-required for unattended default-scope changes without launching winget", func() {
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			for _, command := range []string{sdk.CommandInstall, sdk.CommandUpgrade, sdk.CommandUninstall} {
				req := winBuildReq(command, "", winPkgItems("Git.Git")...)
				req.Options.Unattended = true
				_, err := plugin.ExecuteRequest(context.Background(), req, nil)
				var auth *sdk.AuthorizationError
				Expect(errors.As(err, &auth)).To(BeTrue(), "%s: expected authorization error, got %v", command, err)
				Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired), command)
			}
			Expect(calls()).To(BeEmpty())
		})

		It("allows explicitly scoped unattended operations when elevation matches", func() {
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")

			elevated = false
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build())
			Expect(err).To(Succeed())
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}}).Unattended(true).Build())
			Expect(err).To(Succeed())
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
			Expect(err).To(Succeed())

			elevated = true
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("machine").Item(sdk.PackagesItem{ID: "Docker.DockerDesktop", Packages: []string{"Docker.DockerDesktop"}}).Unattended(true).Build())
			Expect(err).To(Succeed())
			Expect(calls()).To(HaveLen(4))
		})
	})

	It("returns an actionable error when winget is missing from PATH", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandInstall, "", winPkgItems("Git.Git")...))
		Expect(err).To(MatchError(ContainSubstring("winget is not installed or not on PATH")))
		Expect(calls()).To(BeEmpty())
	})
})
