//go:build windows

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type winCallRecord struct {
	Args []string `json:"args"`
}

func captureNotice(run func()) string {
	GinkgoHelper()
	reader, writer, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	defer reader.Close()
	defer writer.Close()
	original := os.Stderr
	defer func() { os.Stderr = original }()
	os.Stderr = writer
	run()
	Expect(writer.Close()).To(Succeed())
	data, err := io.ReadAll(reader)
	Expect(err).NotTo(HaveOccurred())
	return string(data)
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
		winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "install of several packages", command: sdk.CommandInstall, items: winPkgItems("Git.Git", "sharkdp.bat"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade"}),
		winArgv([]string{"install", "--id", "sharkdp.bat", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "user-scope install", command: sdk.CommandInstall, scope: "user", items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade", "--scope", "user"}),
	}},
	{name: "machine-scope install", command: sdk.CommandInstall, scope: "machine", items: winPkgItems("Docker.DockerDesktop"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "Docker.DockerDesktop", "--exact", "--source", "winget"}, desktopFlags("install --quiet --backend=wsl-2 --no-windows-containers"), []string{"--no-upgrade", "--scope", "machine"}),
	}},
	{name: "Store install", command: sdk.CommandInstall, items: winPkgItems("9NBLGGH4NNS1"), nativeArgv: [][]string{
		winArgv([]string{"install", "--id", "9NBLGGH4NNS1", "--exact", "--source", "msstore"}, winChange, []string{"--no-upgrade"}),
	}},
	{name: "uninstall", command: sdk.CommandUninstall, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval),
	}},
	{name: "machine-scope uninstall", command: sdk.CommandUninstall, scope: "machine", items: winPkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval, []string{"--scope", "machine"}),
	}},
	{name: "upgrade", command: sdk.CommandUpgrade, items: winPkgItems("Git.Git"), nativeArgv: [][]string{
		winArgv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange),
	}},
	{name: "machine-scope upgrade", command: sdk.CommandUpgrade, scope: "machine", items: winPkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		winArgv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--scope", "machine"}),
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
		Expect(calls()).To(Equal([][]string{winArgv([]string{"install", "--id", "Google.Chrome", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade", "--scope", "machine"})}))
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
		install := winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade"})
		upgrade := winArgv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange)
		remove := winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval)
		query := func(id string) []string { return winArgv([]string{"list", "--id", id, "--exact"}, winAgree) }

		for command, args := range map[string][]string{sdk.CommandInstall: install, sdk.CommandUpgrade: upgrade, sdk.CommandUninstall: remove} {
			for _, code := range []uint32{0x8A150109, 0x8A15010B} {
				It(fmt.Sprintf("reports successful %s with restart for 0x%X", command, code), func() {
					script(args, code, "", "")
					notice := captureNotice(func() {
						resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(command, "", winPkgItems("Git.Git")...))
						Expect(err).NotTo(HaveOccurred())
						Expect(resp.Results[0].Changes).To(HaveLen(1))
					})
					Expect(notice).To(ContainSubstring("Restart Windows"))
				})
			}
		}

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
			Entry("must restart first", sdk.CommandInstall, install, uint32(0x8A15010A), "winget install Git.Git made no changes. Restart Windows first"),
			Entry("restart before uninstall", sdk.CommandUninstall, remove, uint32(0x8A15010A), "winget uninstall Git.Git made no changes"),
			Entry("policy blocks upgrade", sdk.CommandUpgrade, upgrade, uint32(0x8A15010F), "winget upgrade Git.Git is blocked"),
			Entry("package in use", sdk.CommandInstall, install, uint32(0x8A150101), "in use"),
			Entry("file in use", sdk.CommandInstall, install, uint32(0x8A150103), "in use"),
			Entry("installation in progress", sdk.CommandInstall, install, uint32(0x8A150102), "another installation"),
			Entry("blocked by policy", sdk.CommandInstall, install, uint32(0x8A15010F), "blocked by policy"),
			Entry("absent package on uninstall", sdk.CommandUninstall, remove, uint32(0x8A150014), "Git.Git is not installed"),
			Entry("absent package on upgrade", sdk.CommandUpgrade, upgrade, uint32(0x8A150014), "Git.Git is not installed"),
			Entry("cancelled installer", sdk.CommandInstall, install, uint32(0x8A15010C), "possibly by a declined UAC prompt"),
			Entry("command requires admin", sdk.CommandUninstall, remove, uint32(0x8A150019), "requires administrator rights"),
			Entry("source certificate mismatch", sdk.CommandInstall, install, uint32(0x8A15005E), "update App Installer"),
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

	Context("Visual Studio inventory and changes", func() {
		const (
			empty = "[]"
			shell = `{"instanceId":"A","installationPath":"C:\\Dev's Build Tools","channelId":"VisualStudio.17.Release","installationVersion":"17.10.1.0","isComplete":true,"isLaunchable":true,"packages":[]}`
		)
		query := []string{"-all", "-products", "Microsoft.VisualStudio.Product.BuildTools", "-version", "[17.0,18.0)", "-include", "packages", "-format", "json", "-utf8"}
		add := "--add " + workload + " --add " + component
		install := winArgv([]string{"install", "--id", buildTools, "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade", "--scope", "machine", "--override", "--quiet --wait --norestart " + add})
		modify := []string{"modify", "--installPath", `C:\Dev's Build Tools`, "--channelId", "VisualStudio.17.Release", "--quiet", "--norestart"}
		all := winArgv(modify, strings.Fields(add))
		partial := winArgv(modify, []string{"--add", component})
		withIDs := func(ids ...string) string {
			packages := make([]map[string]string, 0, len(ids))
			for _, id := range ids {
				packages = append(packages, map[string]string{"id": strings.ToUpper(id)})
			}
			data, err := json.Marshal(packages)
			if err != nil {
				panic(err)
			}
			return strings.Replace(shell, "[]", string(data), 1)
		}
		some := withIDs(workload)
		complete := withIDs(workload, component)
		incomplete := strings.Replace(complete, `"isComplete":true`, `"isComplete":false`, 1)
		pending := strings.Replace(incomplete, `"isLaunchable":true`, `"isLaunchable":false,"isRebootRequired":true`, 1)
		older := strings.ReplaceAll(strings.ReplaceAll(complete, "17.10", "17.9"), "Dev's Build Tools", "Older")
		inventory := func(instances ...string) string { return "[" + strings.Join(instances, ",") + "]" }
		var dir string
		BeforeEach(func() {
			elevated = true
			dir = GinkgoT().TempDir()
			GinkgoT().Setenv("DEVEX_FAKE_STUDIO", dir)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(complete))
			DeferCleanup(main.UseInstallerDirectory(dir))
			Expect(os.Link(filepath.Join(fakeBinDir, "winget.exe"), filepath.Join(dir, "fake.exe"))).To(Succeed())
		})
		before := func(output string, code uint32) {
			GinkgoHelper()
			for _, name := range []string{"setup.exe", "vswhere.exe"} {
				Expect(os.Link(filepath.Join(dir, "fake.exe"), filepath.Join(dir, name))).To(Succeed())
			}
			script(query, code, output, "")
		}
		run := func(command string) (sdk.Response, error) {
			return sdktest.RunProvider(context.Background(), plugin, studioRequest(command))
		}
		DescribeTable("installs exactly the missing IDs and verifies the result",
			func(start string, args []string, code uint32) {
				before(start, 0)
				script(args, code, "", "")
				notice := captureNotice(func() {
					resp, err := run(sdk.CommandEnsureInstalled)
					Expect(err).NotTo(HaveOccurred())
					Expect(resp.Results).To(ConsistOf(HaveField("Status", sdk.StatusInstalled)))
					Expect(len(resp.Results[0].Data) > 0).To(Equal(code != 0))
				})
				Expect(strings.Contains(notice, "Restart Windows")).To(Equal(code != 0))
				Expect(strings.Contains(notice, "Notice: License:")).To(Equal(start == empty))
				Expect(calls()).To(Equal([][]string{query, args, query}))
			},
			Entry("fresh", empty, install, uint32(0)),
			Entry("winget needs restart", empty, install, uint32(0x8A150109)),
			Entry("empty shell", inventory(shell), all, uint32(0)),
			Entry("partly installed", inventory(some), partial, uint32(3010)),
			Entry("newest numeric version", inventory(strings.Replace(older, strings.ToUpper(component), "other", 1), shell), all, uint32(1641)),
		)
		It("bootstraps without vswhere, then discovers the newly installed tool", func() {
			resp, err := run(sdk.CommandIsInstalled)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(Equal([]string{"Build Essential"}))
			_, err = run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls()).To(Equal([][]string{install, query}))
		})
		It("uses a complete older instance instead of changing a newer one", func() {
			before(inventory(shell, older), 0)
			resp, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(calls()).To(Equal([][]string{query}))
		})
		It("counts a pending restart and reports it to both visible and silent callers", func() {
			elevated = false
			before(inventory(pending), 0)
			notice := captureNotice(func() {
				resp, err := run(sdk.CommandIsInstalled)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(resp.Results[0].Data).To(MatchJSON(`{"restart_required":true}`))
			})
			Expect(notice).To(ContainSubstring("Restart Windows"))
		})
		It("does not count an incomplete instance even when every ID is present", func() {
			before(inventory(incomplete), 0)
			resp, err := run(sdk.CommandIsInstalled)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(HaveLen(1))
			_, err = run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring("incomplete Visual Studio installation")))
			Expect(calls()).To(Equal([][]string{query, query}))
		})
		It("fails by every missing ID after winget exits zero", func() {
			before(empty, 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(shell))
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(And(ContainSubstring(component), ContainSubstring(workload))))
			Expect(calls()).To(Equal([][]string{query, install, query}))
		})
		It("fails by missing ID after setup exits zero", func() {
			before(inventory(shell), 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(some))
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring(component)))
			Expect(calls()).To(Equal([][]string{query, all, query}))
		})
		It("modifies an instance that reports no channel", func() {
			before(inventory(strings.Replace(shell, "VisualStudio.17.Release", "", 1)), 0)
			_, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls()).To(Equal([][]string{query, winArgv(all[:3], all[5:]), query}))
		})
		It("uses winget upgrade even when the instance already has the IDs", func() {
			args := winArgv([]string{"upgrade", "--id", buildTools, "--exact", "--source", "winget"}, winChange, []string{"--scope", "machine"})
			script(args, 0x8A15002B, "", "")
			resp, err := run(sdk.CommandUpgrade)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(calls()).To(Equal([][]string{args}))
		})
		It("checks again when an earlier item already installed the same product", func() {
			before(empty, 0)
			item := func(name string, ids main.VisualStudio) main.WingetItem {
				return main.WingetItem{PackagesItem: sdk.PackagesItem{ID: name, Packages: []string{buildTools}}, VisualStudio: &ids}
			}
			req := sdktest.NewRequest(sdk.CommandInstall).Scope("system").
				Item(item("first", main.VisualStudio{Workloads: []string{workload}, Components: []string{component}})).
				Item(item("second", main.VisualStudio{Components: []string{component}})).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusInstalled), HaveField("Status", sdk.StatusAlreadyInstalled)))
			Expect(calls()).To(Equal([][]string{query, query, install, query, query}))
		})
		It("checks again after an ordinary item installed the product without the IDs", func() {
			before(empty, 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(shell))
			req := sdktest.NewRequest(sdk.CommandInstall).Scope("system").
				Item(sdk.PackagesItem{ID: "plain", Packages: []string{buildTools}}).
				Item(main.WingetItem{PackagesItem: sdk.PackagesItem{ID: "studio", Packages: []string{buildTools}}, VisualStudio: &main.VisualStudio{Workloads: []string{workload}, Components: []string{component}}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(component))) // the fake inventory stays the same
			Expect(calls()).To(HaveLen(5))
			Expect(calls()[3]).To(Equal(all))
		})
		remove := []string{"uninstall", "--installPath", `C:\Dev's Build Tools`, "--quiet", "--norestart"}
		DescribeTable("removes the whole instance silently and verifies removal", func(code uint32) {
			before(inventory(shell), 0)
			script(remove, code, "", "")
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", empty)
			notice := captureNotice(func() {
				resp, err := run(sdk.CommandUninstall)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
				if code != 0 {
					Expect(resp.Results[0].Data).To(MatchJSON(`{"restart_required":true}`))
				}
			})
			Expect(strings.Contains(notice, "Restart Windows")).To(Equal(code != 0))
			Expect(calls()).To(Equal([][]string{query, remove, query}))
		}, Entry("success", uint32(0)), Entry("restart required", uint32(3010)), Entry("restarting", uint32(1641)))
		It("previews quiet setup uninstall even for a partial instance", func() {
			elevated = false
			before(inventory(some), 0)
			req := studioRequest(sdk.CommandUninstall)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Notes).To(ContainElement(ContainSubstring("whole Visual Studio product")))
			Expect(desc.Notes).NotTo(ContainElement(ContainSubstring(component)))
			Expect(desc.Notes).NotTo(ContainElement(HavePrefix("License:")))
			Expect(desc.Actions[0].Detail).To(ContainSubstring(`setup.exe uninstall --installPath "C:\Dev's Build Tools" --quiet --norestart`))
			req.Options.DryRun = true
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(calls()).To(Equal([][]string{query, query}))
		})
		It("refuses to remove one of several instances even if only one satisfies the item", func() {
			before(inventory(shell, older), 0)
			_, err := run(sdk.CommandUninstall)
			Expect(err).To(MatchError(And(ContainSubstring(`C:\Dev's Build Tools`), ContainSubstring(`C:\Older`))))
			Expect(calls()).To(Equal([][]string{query}))
		})
		It("reports an absent product on uninstall", func() {
			before(empty, 0)
			resp, err := run(sdk.CommandUninstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
			req := studioRequest(sdk.CommandUninstall)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.AlreadySatisfied).To(BeTrue())
			Expect(desc.Actions).To(BeEmpty())
			req.Options.DryRun = true
			resp, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
			Expect(calls()).To(Equal([][]string{query, query, query}))
		})
		It("reports a failed verification after setup uninstall", func() {
			before(inventory(shell), 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER_FAILURE", "1")
			_, err := run(sdk.CommandUninstall)
			Expect(err).To(MatchError(ContainSubstring("vswhere.exe failed")))
			Expect(calls()).To(Equal([][]string{query, remove, query}))
		})
		DescribeTable("validates vswhere fields before launching setup", func(field, value string) {
			var data map[string]any
			Expect(json.Unmarshal([]byte(shell), &data)).To(Succeed())
			data[field] = value
			raw, err := json.Marshal([]any{data})
			Expect(err).NotTo(HaveOccurred())
			before(string(raw), 0)
			_, err = run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring(field)))
			Expect(calls()).To(Equal([][]string{query}))
		}, Entry("empty path", "installationPath", ""), Entry("relative", "installationPath", "VS"), Entry("quote", "installationPath", "C:\\VS\"Dir"), Entry("control", "installationPath", "C:\\VS\nDir"), Entry("switch", "channelId", "-quiet"), Entry("space", "channelId", "VS unstable"), Entry("no id", "instanceId", ""), Entry("no version", "installationVersion", ""))
		DescribeTable("checks IDs after winget reports already installed", func(after string, success bool) {
			before(empty, 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", after)
			script(install, 0x8A150061, "", "")
			_, err := run(sdk.CommandInstall)
			if success {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring(component)))
			}
			Expect(calls()).To(Equal([][]string{query, install, query}))
		}, Entry("still missing", inventory(some), false), Entry("available", inventory(complete), true))
		DescribeTable("only needs winget to bootstrap", func(command, start, after string, args []string) {
			before(start, 0)
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", after)
			_, err := run(command)
			if args == nil {
				Expect(err).To(MatchError(ContainSubstring("winget is not installed")))
				Expect(calls()).To(Equal([][]string{query}))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(calls()).To(Equal([][]string{query, args, query}))
		}, Entry("absent", sdk.CommandInstall, empty, empty, []string(nil)), Entry("modify", sdk.CommandInstall, inventory(shell), inventory(complete), all), Entry("remove", sdk.CommandUninstall, inventory(shell), empty, remove))
		mixed := func(command string) sdk.Request {
			req := studioRequest(command)
			req.Options.Scope = ""
			raw, err := sdk.MarshalItem(main.WingetItem{PackagesItem: sdk.PackagesItem{ID: "Git.Git"}, Scope: "machine"})
			Expect(err).NotTo(HaveOccurred())
			req.Items = append(req.Items, raw)
			return req
		}
		gitQuery := winArgv([]string{"list", "--id", "Git.Git", "--exact", "--scope", "machine"}, winAgree)
		DescribeTable("keeps scope and results for mixed requests", func(command string, git []string) {
			before(inventory(shell), 0)
			if command == sdk.CommandUninstall {
				GinkgoT().Setenv("DEVEX_FAKE_AFTER", empty)
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, mixed(command))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			switch command {
			case sdk.CommandEnsureInstalled:
				Expect(calls()).To(Equal([][]string{git, query, all, query}))
			case sdk.CommandIsInstalled:
				Expect(calls()).To(Equal([][]string{query, git}))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
				Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			case sdk.CommandUninstall:
				Expect(calls()).To(Equal([][]string{query, remove, query, git}))
			default:
				Expect(calls()).To(Equal([][]string{query, all, query, git}))
			}
		}, Entry("install", sdk.CommandInstall, winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade", "--scope", "machine"})), Entry("ensure", sdk.CommandEnsureInstalled, gitQuery), Entry("check", sdk.CommandIsInstalled, gitQuery), Entry("remove", sdk.CommandUninstall, winArgv([]string{"uninstall", "--id", "Git.Git", "--exact"}, winRemoval, []string{"--scope", "machine"})))
		It("describes and dry runs a mixed batch without changes", func() {
			before(inventory(shell), 0)
			req := mixed(sdk.CommandInstall)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(HaveLen(2))
			Expect(desc.Actions[0].Detail).To(ContainSubstring("setup.exe modify"))
			Expect(desc.Actions[1].Detail).To(ContainSubstring("Git.Git"))
			req.Options.DryRun = true
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(calls()).To(Equal([][]string{query, query}))
		})
		DescribeTable("keeps the debug log of setup.exe off the terminal", func(code uint32) {
			before(inventory(shell), 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(complete))
			script(all, code, "[1f08:0001] debug line", "at System.Threading.Tasks.Task.Execute()")
			captured, err := os.Create(filepath.Join(GinkgoT().TempDir(), "stderr"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(captured.Close)
			original := os.Stderr
			os.Stderr = captured
			DeferCleanup(func() { os.Stderr = original })
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = run(sdk.CommandInstall)
			})
			os.Stderr = original
			Expect(err != nil).To(Equal(code != 0))
			diagnostics, err := os.ReadFile(captured.Name())
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring(`%TEMP%\dd_*.log`))
			Expect(output + string(diagnostics)).NotTo(Or(ContainSubstring("debug line"), ContainSubstring("System.Threading")))
		}, Entry("after a change", uint32(0)), Entry("after a failure", uint32(9191)))
		DescribeTable("stops when setup.exe is there without vswhere.exe", func(command string) {
			Expect(os.Link(filepath.Join(dir, "fake.exe"), filepath.Join(dir, "setup.exe"))).To(Succeed())
			_, err := run(command)
			Expect(err).To(MatchError(And(ContainSubstring("cannot tell whether"), ContainSubstring("vswhere.exe is missing"))))
			Expect(calls()).To(BeEmpty())
		}, Entry("check", sdk.CommandIsInstalled), Entry("install", sdk.CommandInstall), Entry("uninstall", sdk.CommandUninstall))
		It("has nothing to uninstall without Visual Studio Installer", func() {
			resp, err := run(sdk.CommandUninstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
		})
		It("keeps the scope setting for the other packages", func() {
			before(inventory(complete), 0)
			req := studioRequest(sdk.CommandIsInstalled)
			req.Options.Scope = ""
			req.Settings = []byte(`{"scope":"user"}`)
			raw, err := sdk.MarshalItem(main.WingetItem{PackagesItem: sdk.PackagesItem{ID: "Git.Git"}})
			Expect(err).NotTo(HaveOccurred())
			req.Items = append(req.Items, raw)
			_, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls()).To(Equal([][]string{query, winArgv([]string{"list", "--id", "Git.Git", "--exact", "--scope", "user"}, winAgree)}))

			req.Command, req.Settings = sdk.CommandInstall, []byte(`{"scope":"machine"}`)
			_, err = plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError(ContainSubstring("scope: system")))
		})
		It("reports a cancelled uninstall without pretending the instance is gone", func() {
			before(inventory(complete), 0)
			script(remove, 1602, "", "")
			resp, err := run(sdk.CommandUninstall)
			Expect(err).To(MatchError(ContainSubstring("cancelled")))
			Expect(resp.Results[0].Data).To(MatchJSON(`{"reason":"cancelled"}`))
			Expect(calls()).To(Equal([][]string{query, remove}))
		})
		It("fails when setup reports success but the instance remains", func() {
			before(inventory(complete), 0)
			GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(shell))
			_, err := run(sdk.CommandUninstall)
			Expect(err).To(MatchError(ContainSubstring("still installed")))
			Expect(calls()).To(Equal([][]string{query, remove, query}))
		})
		DescribeTable("never treats a failed probe as absence", func(output string, code uint32) {
			before(output, code)
			_, err := run(sdk.CommandInstall)
			Expect(err).To(MatchError(ContainSubstring("vswhere")))
			Expect(calls()).To(Equal([][]string{query}))
		}, Entry("bad JSON", "[", uint32(0)), Entry("null", "null", uint32(0)), Entry("failure", empty, uint32(1)))
		It("does not run an elevated change from an unattended normal terminal", func() {
			elevated = false
			before(inventory(some), 0)
			req := studioRequest(sdk.CommandInstall)
			req.Options.Unattended = true
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError(ContainSubstring("Run as administrator")))
			Expect(calls()).To(Equal([][]string{query}))
		})
		It("does nothing after cancellation", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, studioRequest(sdk.CommandInstall), nil)
			Expect(err).To(MatchError(context.Canceled))
			Expect(calls()).To(BeEmpty())
		})
		DescribeTable("previews from a regular terminal without making changes", func(start, detail string, satisfied bool) {
			elevated = false
			if start != "" {
				before(start, 0)
			}
			req := studioRequest(sdk.CommandDescribe)
			req.TargetCommand = sdk.CommandInstall
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			var desc sdk.Description
			Expect(json.Unmarshal(resp.Results[0].Data, &desc)).To(Succeed())
			Expect(desc.AlreadySatisfied).To(Equal(satisfied))
			Expect(strings.Contains(strings.Join(desc.Notes, " "), "License:")).To(Equal(start == "" || start == empty))
			for _, text := range []string{detail, component, workload, "Run as administrator", "restart", "System scope"} {
				Expect(strings.Join(desc.Notes, " ")).To(ContainSubstring(text))
			}
			req = studioRequest(sdk.CommandInstall)
			req.Options.DryRun = true
			resp, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status == sdk.StatusAlreadyInstalled).To(Equal(satisfied))
			if start == "" {
				Expect(calls()).To(BeEmpty())
			} else {
				Expect(calls()).To(Equal([][]string{query, query}))
			}
		}, Entry("absent", "", "--override", false), Entry("fresh", empty, "--quiet --wait --norestart "+add, false), Entry("shell", inventory(shell), "--norestart "+add, false), Entry("partial", inventory(some), "--norestart --add "+component, false), Entry("complete", inventory(complete), "Already satisfied", true))
		Context("Visual Studio extensions", func() {
			const other = `{"id":"Component.Existing","extension":true}`
			extensionQuery := winArgv(query[:2], []string{"Microsoft.VisualStudio.Product.Community"}, query[3:])
			freshArgs := winArgv(install[:2], []string{community}, install[3:len(install)-1], []string{"--quiet --wait --norestart --add " + workload})
			baseArgs := winArgv(modify, []string{"--add", workload})
			fixture := func(base string, present bool) string {
				record := strings.Replace(base, `"packages":[`, `"packages":[`+other+`,{"id":"COMPONENT.`+strings.ToUpper(vsix)+`","extension":`+strconv.FormatBool(present)+`},`, 1)
				return inventory(record)
			}
			start := func(initial string) {
				before(empty, 0)
				script(extensionQuery, 0, initial, "")
				GinkgoT().Setenv("DEVEX_FAKE_AFTER", fixture(some, false))
				GinkgoT().Setenv("DEVEX_FAKE_AFTER_CONFIG", fixture(some, true))
			}
			request := func() sdk.Request {
				return extensionRequest(community, []map[string]string{extension(marketName, vsix), extension("tools.Other", "Existing")}, true)
			}
			checkFile := func(args []string) {
				GinkgoHelper()
				Expect(args).To(HaveLen(9))
				path := args[6]
				Expect(filepath.IsAbs(path)).To(BeTrue())
				Expect(filepath.Ext(path)).To(Equal(".vsconfig"))
				Expect(args).To(Equal(winArgv(modify[:5], []string{"--config", path, "--quiet", "--norestart"})))
				_, err := os.Stat(path)
				Expect(os.IsNotExist(err)).To(BeTrue())
				data, err := os.ReadFile(filepath.Join(dir, "config.json"))
				Expect(err).NotTo(HaveOccurred())
				Expect(data).To(MatchJSON(`{"version":"1.0","components":[],"extensions":["https://marketplace.visualstudio.com/items?itemName=vsext.RegexMatchVisualizer"]}`))
			}
			DescribeTable("checks both commands and removes the temporary file", func(fresh bool, baseCode, configCode uint32) {
				initial, args := inventory(shell), baseArgs
				if fresh {
					initial, args = empty, freshArgs
				}
				start(initial)
				script(args, baseCode, "", "")
				GinkgoT().Setenv("DEVEX_FAKE_CONFIG_EXIT", fmt.Sprint(configCode))
				resp, err := sdktest.RunProvider(context.Background(), plugin, request())
				recorded := calls()
				if baseCode == 1602 {
					Expect(err).To(HaveOccurred())
					Expect(recorded).To(Equal([][]string{extensionQuery, args}))
					Expect(resp.Results[0].Data).To(MatchJSON(`{"reason":"cancelled"}`))
					return
				}
				Expect(len(recorded)).To(BeNumerically(">=", 4), "%v", err)
				Expect(recorded[:3]).To(Equal([][]string{extensionQuery, args, extensionQuery}))
				checkFile(recorded[3])
				if configCode == 5004 {
					Expect(err).To(HaveOccurred())
					Expect(resp.Results[0].Data).To(MatchJSON(`{"reason":"cancelled"}`))
					return
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(recorded[4:]).To(Equal([][]string{extensionQuery}))
				if baseCode != 0 || configCode != 0 {
					Expect(resp.Results[0].Data).To(MatchJSON(`{"restart_required":true}`))
				}
			}, Entry("fresh", true, uint32(0), uint32(0)), Entry("modify", false, uint32(0), uint32(0)),
				Entry("restart first", true, uint32(0x8A150109), uint32(0)), Entry("restart second", false, uint32(0), uint32(3010)),
				Entry("installed despite exit 1", false, uint32(3010), uint32(1)), Entry("cancelled first", false, uint32(1602), uint32(0)), Entry("cancelled second", false, uint32(0), uint32(5004)))
			DescribeTable("fails with guidance if setup did not install the extension", func(code string) {
				start(fixture(some, false))
				GinkgoT().Setenv("DEVEX_FAKE_AFTER_CONFIG", fixture(some, false))
				GinkgoT().Setenv("DEVEX_FAKE_CONFIG_EXIT", code)
				_, err := sdktest.RunProvider(context.Background(), plugin, request())
				Expect(err).To(MatchError(ContainSubstring("extensions not installed: " + marketName + ". Check that each one exists, is signed")))
				checkFile(calls()[1])
			}, Entry("silent failure", "0"), Entry("invalid signature", "1"))
			It("fails while a restart is pending if the extension is still missing", func() {
				start(inventory(shell))
				GinkgoT().Setenv("DEVEX_FAKE_AFTER_CONFIG", fixture(some, false))
				script(baseArgs, 3010, "", "")
				GinkgoT().Setenv("DEVEX_FAKE_CONFIG_EXIT", "1")
				resp, err := sdktest.RunProvider(context.Background(), plugin, request())
				Expect(err).To(MatchError(ContainSubstring("extensions not installed: " + marketName + ". Restart Windows, then run the install again.")))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			})
			It("does not count a component without the extension flag", func() {
				start(fixture(some, false))
				req := request()
				req.Command = sdk.CommandIsInstalled
				resp, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.MissingItems()).To(Equal([]string{"IDE"}))
				Expect(calls()).To(Equal([][]string{extensionQuery}))
			})
			It("skips a fully satisfied instance", func() {
				start(fixture(some, true))
				req := request()
				for _, cmd := range []string{sdk.CommandIsInstalled, sdk.CommandInstall} {
					req.Command = cmd
					resp, err := sdktest.RunProvider(context.Background(), plugin, req)
					Expect(err).NotTo(HaveOccurred())
					Expect(resp.MissingItems()).To(BeEmpty())
				}
				Expect(calls()).To(Equal([][]string{extensionQuery, extensionQuery}))
			})
		})
		It("reports a restart for an already satisfied install", func() {
			before(inventory(pending), 0)
			resp, err := run(sdk.CommandInstall)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[0].Data).To(MatchJSON(`{"restart_required":true}`))
		})
		DescribeTable("adds exactly the missing SDK and checks it", func(fresh, verified bool) {
			fakeChannel("unavailable")
			args := winArgv(modify, []string{"--add", sdkID})
			if fresh {
				before(empty, 0)
				args = winArgv(install[:len(install)-1], []string{"--quiet --wait --norestart --add " + sdkID})
			} else {
				before(inventory(complete), 0)
			}
			if verified {
				GinkgoT().Setenv("DEVEX_FAKE_AFTER", inventory(withIDs(sdkID)))
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdkRequest(sdk.CommandInstall, buildTools, version))
			if verified {
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			} else {
				Expect(err).To(MatchError(And(ContainSubstring(sdkID), ContainSubstring("Windows SDK "+version))))
			}
			Expect(calls()).To(Equal([][]string{query, args, query}))
		}, Entry("fresh", true, true), Entry("modify", false, true), Entry("unverified", false, false))
		It("does not look up present SDKs or query the catalog for inventory, upgrade or removal", func() {
			hits := fakeChannel("")
			before(inventory(withIDs(sdkID)), 0)
			for _, cmd := range []string{sdk.CommandInstall, sdk.CommandIsInstalled, sdk.CommandUpgrade, sdk.CommandUninstall} {
				req := sdkRequest(cmd, buildTools, version)
				req.Options.DryRun = cmd == sdk.CommandUninstall || cmd == sdk.CommandUpgrade
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(hits.Load()).To(BeZero())
		})
		DescribeTable("explains winget failures for Visual Studio", func(code uint32, text, reason string) {
			before(empty, 0)
			script(install, code, "", "")
			resp, err := run(sdk.CommandEnsureInstalled)
			Expect(err).To(MatchError(ContainSubstring(text)))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			if reason != "" {
				Expect(resp.Results[0].Data).To(MatchJSON(fmt.Sprintf(`{"reason":%q}`, reason)))
			}
		}, Entry("network", uint32(0x8A150107), "network", ""), Entry("installer check", uint32(0x8A15010F), "installer checks", ""),
			Entry("cancelled", uint32(0x8A15010C), "cancelled", "cancelled"), Entry("administrator", uint32(0x8A150019), "administrator", "administrator_rights"), Entry("declined", uint32(0x800704C7), "declined", "administrator_rights"))
		for code, reason := range map[uint32]string{
			5003: "network", 0xC0005291: "network", 5005: "arguments", 8001: "Arm", 8002: "background download", 8003: "out of support", 8004: "directory", 8005: "verification", 0xC000013A: "closed", 740: "administrator", 1602: "cancelled", 5004: "cancelled", 1001: "another installation", 1618: "another installation", 1003: "Close it", 8006: "Close it", 5007: "requirements", 8010: "requirements", 9191: `%TEMP%\dd_*.log`, 0x800704C7: "declined"} {
			It(fmt.Sprintf("explains setup exit %d", code), func() {
				before(inventory(shell), 0)
				script(all, code, "", "")
				resp, err := run(sdk.CommandInstall)
				Expect(err).To(MatchError(ContainSubstring(reason)))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				Expect(resp.Results[0].Error).To(ContainSubstring(reason))
				switch code {
				case 740, 0x800704C7:
					Expect(resp.Results[0].Data).To(MatchJSON(`{"reason":"administrator_rights"}`))
				case 1602, 5004, 0xC000013A:
					Expect(resp.Results[0].Data).To(MatchJSON(`{"reason":"cancelled"}`))
				}
				Expect(calls()).To(Equal([][]string{query, all}))
			})
		}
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
					winArgv([]string{"install", "--id", "Docker.DockerDesktop", "--exact", "--source", "winget"}, desktopFlags("install --quiet --backend=wsl-2 --no-windows-containers"), []string{"--no-upgrade", "--scope", "machine"}),
				}))
			} else {
				_, err = manager.Run(context.Background(), "package-manager-winget", winBuildReq(sdk.CommandInstall, "user", winPkgItems("Git.Git")...), opts)
				Expect(err).To(Succeed())
				Expect(calls()).To(Equal([][]string{
					winArgv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, winChange, []string{"--no-upgrade", "--scope", "user"}),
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
