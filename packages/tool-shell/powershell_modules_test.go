package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type recordedPSCall struct {
	edition string
	script  string
}

type fakePSModulesEnv struct {
	repoExists   bool
	repoPolicy   string
	repoLocation string
	nugetOK      map[string]bool
	userRoots    map[string]string
	installed    map[string][]psLocalModule
	gallery      map[string][]psFoundModule
	calls        []recordedPSCall
	onInstall    func(ed powershell.Edition, script string) error
	verifyFail   map[string]bool
}

func newFakePSModulesEnv() *fakePSModulesEnv {
	return &fakePSModulesEnv{
		repoExists:   true,
		repoPolicy:   "Trusted",
		repoLocation: "https://www.powershellgallery.com/api/v2",
		nugetOK:      map[string]bool{psEditionCoreKey: true, psEditionDesktopKey: true},
		userRoots: map[string]string{
			psEditionCoreKey:    `C:\Users\tester\OneDrive\Documents\PowerShell\Modules`,
			psEditionDesktopKey: `C:\Users\tester\OneDrive\Documents\WindowsPowerShell\Modules`,
		},
		installed:  map[string][]psLocalModule{},
		gallery:    map[string][]psFoundModule{},
		verifyFail: map[string]bool{},
	}
}

func (f *fakePSModulesEnv) run(_ context.Context, ed powershell.Edition, script string) ([]byte, error) {
	key := psEditionKey(ed)
	f.calls = append(f.calls, recordedPSCall{edition: key, script: script})

	switch {
	case strings.Contains(script, "Get-PackageProvider"):
		return json.Marshal(psRepoCheckResp{
			NuGetOK:            f.nugetOK[key],
			RepoExists:         f.repoExists,
			InstallationPolicy: f.repoPolicy,
			SourceLocation:     f.repoLocation,
		})
	case strings.Contains(script, "Find-Module"):
		name := extractQuotedAfter(script, "Name = ")
		ver := extractQuotedAfter(script, "$params['RequiredVersion'] = ")
		mods, ok := f.gallery[strings.ToLower(name)]
		if !ok {
			return nil, errors.New("No match was found for the specified search criteria")
		}
		if ver != "" && mods[0].Version != ver {
			return nil, errors.New("No match was found for the specified version")
		}
		return json.Marshal(map[string]any{"modules": mods})
	case strings.Contains(script, "Install-Module"):
		if f.onInstall != nil {
			if err := f.onInstall(ed, script); err != nil {
				return nil, err
			}
		}
		if !strings.EqualFold(f.repoPolicy, "Trusted") {
			return nil, errors.New("Repository PSGallery is not trusted")
		}
		name := extractQuotedAfter(script, "Install-Module -Name ")
		ver := extractQuotedAfter(script, "-RequiredVersion ")
		f.installed[key] = append(f.installed[key], psLocalModule{
			Name:     name,
			Version:  ver,
			Location: f.userRoots[key] + `\` + name + `\` + ver,
		})
		return nil, nil
	case strings.Contains(script, "Get-InstalledModule"):
		name := extractQuotedAfter(script, "Get-InstalledModule -Name ")
		ver := extractQuotedAfter(script, "-RequiredVersion ")
		if f.verifyFail[strings.ToLower(name)] {
			return json.Marshal(map[string]any{"user_root": f.userRoots[key], "installed": []any{}, "available": []any{}})
		}
		var matches []psLocalModule
		for _, m := range f.installed[key] {
			if strings.EqualFold(m.Name, name) && m.Version == ver {
				matches = append(matches, m)
			}
		}
		return json.Marshal(map[string]any{"user_root": f.userRoots[key], "installed": matches, "available": matches})
	case strings.Contains(script, "Uninstall-Module"):
		name := extractQuotedAfter(script, "Uninstall-Module -Name ")
		ver := extractQuotedAfter(script, "-RequiredVersion ")
		var kept []psLocalModule
		for _, m := range f.installed[key] {
			if strings.EqualFold(m.Name, name) && m.Version == ver {
				continue
			}
			kept = append(kept, m)
		}
		f.installed[key] = kept
		return nil, nil
	case strings.Contains(script, "Get-Module -ListAvailable"):
		return json.Marshal(map[string]any{"user_root": f.userRoots[key], "modules": f.installed[key]})
	default:
		return nil, errors.New("unexpected script in fake runner")
	}
}

func extractQuotedAfter(script, marker string) string {
	_, rest, ok := strings.Cut(script, marker)
	if !ok || !strings.HasPrefix(rest, "'") {
		return ""
	}
	rest = rest[1:]
	val, _, _ := strings.Cut(rest, "'")
	return val
}

var _ = Describe("powershell-modules command", func() {
	var (
		plugin   *ShellPlugin
		root     string
		stateDir string
		editions []powershell.Edition
		env      *fakePSModulesEnv
	)

	BeforeEach(func() {
		plugin = NewShellPlugin()
		root = GinkgoT().TempDir()
		stateDir = filepath.Join(root, "state")
		testhost.SetHome(GinkgoT(), root)
		GinkgoT().Setenv("DEVEX_STATE_DIR", stateDir)
		GinkgoT().Setenv("LOCALAPPDATA", filepath.Join(root, "local"))

		editions = []powershell.Edition{
			{Name: "PowerShell 7", Program: "pwsh.exe", Version: "7.7.1", Core: true, Profile: filepath.Join(root, "ps7.ps1"), Policy: "RemoteSigned"},
			{Name: "Windows PowerShell 5.1", Program: "powershell.exe", Version: "5.1.26100", Core: false, Profile: filepath.Join(root, "ps51.ps1"), Policy: "RemoteSigned"},
		}
		env = newFakePSModulesEnv()
		useFakeWindowsPlatform(true)
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return append([]powershell.Edition(nil), editions...), nil
		}))
		prevRun := psRunScript
		psRunScript = env.run
		DeferCleanup(func() { psRunScript = prevRun })
	})

	It("installs listed modules with exact safe Install-Module arguments and records pending then installed", func() {
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation, PowerShellVersion: "5.0"}}
		env.gallery["terminal-icons"] = []psFoundModule{{Name: "Terminal-Icons", Version: "0.11.0", Repository: "PSGallery", SourceLocation: env.repoLocation, PowerShellVersion: "5.1"}}

		sawPending := false
		env.onInstall = func(_ powershell.Edition, _ string) error {
			st, err := loadPSModuleState()
			Expect(err).NotTo(HaveOccurred())
			for _, rec := range st.Modules {
				if rec.Status == psStatePending {
					sawPending = true
				}
			}
			return nil
		}

		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply", Packages: []string{"apply"}}).
			Settings(map[string]any{
				"powershell_modules": []any{
					"posh-git",
					map[string]any{"name": "Terminal-Icons", "version": "0.11.0"},
				},
			}).Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(sawPending).To(BeTrue())
		Expect(resp.Results).To(HaveLen(5), "two modules in two editions, and the requested item")
		for _, res := range resp.Results {
			Expect(res.Status).To(Equal(sdk.StatusInstalled))
		}

		// Inspect exact Install-Module commands.
		var installScripts []string
		for _, call := range env.calls {
			if strings.Contains(call.script, "Install-Module") {
				installScripts = append(installScripts, call.script)
			}
		}
		Expect(installScripts).To(HaveLen(4))
		for _, s := range installScripts {
			Expect(s).To(ContainSubstring("-Scope CurrentUser -ErrorAction Stop"))
			Expect(s).To(ContainSubstring("-Repository 'PSGallery'"))
			Expect(s).To(ContainSubstring("Get-PSRepository -Name 'PSGallery'"))
			Expect(s).To(ContainSubstring("InstallationPolicy -ne 'Trusted'"))
			for _, forbidden := range []string{"-Force", "-SkipPublisherCheck", "-AllowClobber", "Set-PSRepository", "Register-PSRepository", "Set-ExecutionPolicy", "Install-PackageProvider"} {
				// Set-PSRepository appears only inside the thrown user instruction string, never as a command.
				if forbidden == "Set-PSRepository" {
					Expect(s).NotTo(MatchRegexp(`(?m)^\s*Set-PSRepository`))
					continue
				}
				Expect(s).NotTo(ContainSubstring(forbidden))
			}
		}
		Expect(installScripts[0]).To(ContainSubstring("Install-Module -Name 'posh-git' -RequiredVersion '1.1.0' -Repository 'PSGallery' -Scope CurrentUser -ErrorAction Stop"))

		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(HaveLen(4))
		for _, rec := range st.Modules {
			Expect(rec.Status).To(Equal(psStateInstalled))
		}
	})

	It("supports catalog entry invocation shape with item id separate from action package", func() {
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "powershell-profile-modules", Packages: []string{"apply"}}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(3))
		Expect(resp.Results).To(ContainElement(sdk.Result{Item: "powershell-profile-modules", Status: sdk.StatusInstalled}))
	})

	It("refuses untrusted and missing repositories without installing anything", func() {
		env.repoPolicy = "Untrusted"
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(
			ContainSubstring("not trusted"),
			ContainSubstring("Set-PSRepository -Name PSGallery -InstallationPolicy Trusted"),
			ContainSubstring("does not change repository trust"),
		)))
		for _, call := range env.calls {
			Expect(call.script).NotTo(ContainSubstring("Install-Module"))
		}

		env.repoExists = false
		env.calls = nil
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("not registered or trusted")))
	})

	It("fails without recording if trust changes between pre-check and install", func() {
		script, err := buildInstallModuleScript("posh-git", "1.1.0", "PSGallery")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Index(script, "InstallationPolicy -ne 'Trusted'")).To(BeNumerically("<", strings.Index(script, "\nInstall-Module")))
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		env.onInstall = func(_ powershell.Edition, _ string) error {
			env.repoPolicy = "Untrusted"
			return nil
		}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("not trusted")))
		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(BeEmpty())
	})

	DescribeTable("refuses blocking execution policies without reporting anything installed",
		func(policy, wantSubstr string) {
			editions = []powershell.Edition{
				{Name: "PowerShell 7", Program: "pwsh.exe", Version: "7.7.1", Core: true, Profile: filepath.Join(root, "ps7.ps1"), Policy: policy},
			}
			req := sdktest.NewRequest(psModulesCommand).
				Item(ShellItem{ID: "apply"}).
				Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(
				ContainSubstring("PowerShell 7"),
				ContainSubstring(wantSubstr),
				ContainSubstring("Set-ExecutionPolicy -Scope CurrentUser RemoteSigned"),
			)))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(env.calls).To(BeEmpty())
		},
		Entry("Restricted", "Restricted", "Restricted"),
		Entry("AllSigned", "AllSigned", "AllSigned"),
		Entry("unreadable", "", "unreadable"),
	)

	It("reports missing NuGet provider with user command in 5.1", func() {
		env.nugetOK[psEditionDesktopKey] = false
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(
			ContainSubstring("Windows PowerShell 5.1"),
			ContainSubstring("Install-PackageProvider -Name NuGet -MinimumVersion 2.8.5.201 -Scope CurrentUser"),
		)))
		// PowerShell 7 still succeeded.
		res7, ok := resp.ResultFor("PowerShell 7/posh-git")
		Expect(ok).To(BeTrue())
		Expect(res7.Status).To(Equal(sdk.StatusInstalled))
	})

	It("refuses an undeclared missing dependency before installing and names it", func() {
		env.gallery["appmod"] = []psFoundModule{
			{Name: "AppMod", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation, Dependencies: psJSONList[string]{"SecretDep"}},
			{Name: "SecretDep", Version: "2.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation},
		}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"AppMod"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(
			ContainSubstring("AppMod"),
			ContainSubstring("SecretDep"),
		)))
		for _, call := range env.calls {
			Expect(call.script).NotTo(ContainSubstring("Install-Module"))
		}
	})

	It("installs listed dependencies before the module that depends on them", func() {
		editions = editions[:1]
		env.gallery["appmod"] = []psFoundModule{
			{Name: "AppMod", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation, Dependencies: psJSONList[string]{"BaseDep"}},
			{Name: "BaseDep", Version: "2.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation},
		}
		env.gallery["basedep"] = []psFoundModule{
			{Name: "BaseDep", Version: "2.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation},
		}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"AppMod", "BaseDep"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())

		var order []string
		for _, call := range env.calls {
			if strings.Contains(call.script, "Install-Module") {
				order = append(order, extractQuotedAfter(call.script, "Install-Module -Name "))
			}
		}
		Expect(order).To(Equal([]string{"BaseDep", "AppMod"}))
	})

	It("skips an edition older than PowerShellVersion and errors when no installed edition satisfies it", func() {
		env.gallery["ps7only"] = []psFoundModule{{Name: "PS7Only", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation, PowerShellVersion: "7.0"}}
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"PS7Only"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		res7, _ := resp.ResultFor("PowerShell 7/PS7Only")
		Expect(res7.Status).To(Equal(sdk.StatusInstalled))
		res51, _ := resp.ResultFor("Windows PowerShell 5.1/PS7Only")
		Expect(res51.Status).To(Equal(sdk.StatusSkipped))

		// Now require PowerShell 8.0 so neither edition can take it.
		env.gallery["ps8only"] = []psFoundModule{{Name: "PS8Only", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation, PowerShellVersion: "8.0"}}
		req2 := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"PS8Only"}}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, req2)
		Expect(err).To(MatchError(ContainSubstring("no installed PowerShell edition satisfies")))
	})

	It("leaves user-installed modules untouched and unrecorded, and removes only DevEx-owned dropped modules", func() {
		editions = editions[:1]
		env.installed[psEditionCoreKey] = []psLocalModule{
			{Name: "UserMod", Version: "1.0.0", Location: env.userRoots[psEditionCoreKey] + `\UserMod\1.0.0`},
		}
		env.gallery["devexmod"] = []psFoundModule{{Name: "DevExMod", Version: "2.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}

		req1 := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"UserMod", "DevExMod"}}).
			Build()
		resp1, err := sdktest.RunProvider(context.Background(), plugin, req1)
		Expect(err).NotTo(HaveOccurred())
		userRes, _ := resp1.ResultFor("PowerShell 7/UserMod")
		Expect(userRes.Status).To(Equal(sdk.StatusAlreadyInstalled))

		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(Equal([]psModuleRecord{{Edition: psEditionCoreKey, Name: "DevExMod", Version: "2.0.0", Status: psStateInstalled}}))

		// Drop both from list: only DevExMod is uninstalled; UserMod remains untouched.
		req2 := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{}}).
			Build()
		resp2, err := sdktest.RunProvider(context.Background(), plugin, req2)
		Expect(err).NotTo(HaveOccurred())
		rmRes, _ := resp2.ResultFor("PowerShell 7/DevExMod")
		Expect(rmRes.Status).To(Equal(sdk.StatusRemoved))
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1))
		Expect(env.installed[psEditionCoreKey][0].Name).To(Equal("UserMod"))
	})

	It("replaces a changed version pin and preserves the old version if a wrong pin fails Find-Module", func() {
		editions = editions[:1]
		env.gallery["terminal-icons"] = []psFoundModule{{Name: "Terminal-Icons", Version: "0.10.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}

		reqInstall := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{map[string]any{"name": "Terminal-Icons", "version": "0.10.0"}}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, reqInstall)
		Expect(err).NotTo(HaveOccurred())

		// Wrong pin: Find-Module fails and 0.10.0 stays installed and recorded.
		reqWrong := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{map[string]any{"name": "Terminal-Icons", "version": "99.99.99"}}}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, reqWrong)
		Expect(err).To(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1))
		Expect(env.installed[psEditionCoreKey][0].Version).To(Equal("0.10.0"))

		// Valid new pin: installs 0.11.0 first, then uninstalls 0.10.0.
		env.gallery["terminal-icons"] = []psFoundModule{{Name: "Terminal-Icons", Version: "0.11.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		reqUpgrade := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{map[string]any{"name": "Terminal-Icons", "version": "0.11.0"}}}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, reqUpgrade)
		Expect(err).NotTo(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1))
		Expect(env.installed[psEditionCoreKey][0].Version).To(Equal("0.11.0"))
		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(Equal([]psModuleRecord{{Edition: psEditionCoreKey, Name: "Terminal-Icons", Version: "0.11.0", Status: psStateInstalled}}))
	})

	It("supports remove for all or named modules without touching user modules", func() {
		editions = editions[:1]
		env.installed[psEditionCoreKey] = []psLocalModule{
			{Name: "ModA", Version: "1.0.0", Location: env.userRoots[psEditionCoreKey] + `\ModA\1.0.0`},
			{Name: "ModB", Version: "1.0.0", Location: env.userRoots[psEditionCoreKey] + `\ModB\1.0.0`},
			{Name: "UserOnly", Version: "1.0.0", Location: env.userRoots[psEditionCoreKey] + `\UserOnly\1.0.0`},
		}
		Expect(savePSModuleState(&psModuleState{
			Version: psModuleStateVersion,
			Modules: []psModuleRecord{
				{Edition: psEditionCoreKey, Name: "ModA", Version: "1.0.0", Status: psStateInstalled},
				{Edition: psEditionCoreKey, Name: "ModB", Version: "1.0.0", Status: psStateInstalled},
			},
		})).To(Succeed())

		// Named remove: only ModA removed, UserOnly untouched.
		reqNamed := sdktest.NewRequest(psModulesCommand).
			Items(ShellItem{ID: "remove"}, ShellItem{ID: "ModA"}, ShellItem{ID: "UserOnly"}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, reqNamed)
		Expect(err).NotTo(HaveOccurred())
		resA, _ := resp.ResultFor("PowerShell 7/ModA")
		Expect(resA.Status).To(Equal(sdk.StatusRemoved))
		resUser, _ := resp.ResultFor("PowerShell 7/UserOnly")
		Expect(resUser.Status).To(Equal(sdk.StatusNotInstalled))
		// DevEx counts a requested item without a result as failed.
		for item, status := range map[string]sdk.ResultStatus{"remove": sdk.StatusRemoved, "ModA": sdk.StatusRemoved, "UserOnly": sdk.StatusNotInstalled} {
			answer, ok := resp.ResultFor(item)
			Expect(ok).To(BeTrue(), item)
			Expect(answer.Status).To(Equal(status), item)
		}
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(2))

		// Remove all remaining DevEx-installed modules (ModB).
		reqAll := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: "remove"}).Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, reqAll)
		Expect(err).NotTo(HaveOccurred())
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1))
		Expect(env.installed[psEditionCoreKey][0].Name).To(Equal("UserOnly"))
	})

	It("handles partial failures without hiding or undoing successful modules", func() {
		editions = editions[:1]
		env.gallery["goodmod"] = []psFoundModule{{Name: "GoodMod", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		env.gallery["badverify"] = []psFoundModule{{Name: "BadVerify", Version: "1.0.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		env.verifyFail["badverify"] = true

		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"GoodMod", "BadVerify"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("BadVerify")))

		goodRes, ok := resp.ResultFor("PowerShell 7/GoodMod")
		Expect(ok).To(BeTrue())
		Expect(goodRes.Status).To(Equal(sdk.StatusInstalled))
		badRes, ok := resp.ResultFor("PowerShell 7/BadVerify")
		Expect(ok).To(BeTrue())
		Expect(badRes.Status).To(Equal(sdk.StatusFailed))

		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(Equal([]psModuleRecord{{Edition: psEditionCoreKey, Name: "GoodMod", Version: "1.0.0", Status: psStateInstalled}}))
	})

	It("answers the requested item through each change, and not when a module fails", func() {
		editions = editions[:1]
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		answer := func(action string, modules ...any) sdk.ResultStatus {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(psModulesCommand).
				Item(ShellItem{ID: action, Packages: []string{action}}).
				Settings(map[string]any{"powershell_modules": modules}).
				Build())
			result, _ := resp.ResultFor(action)
			Expect(err != nil).To(Equal(result.Status == sdk.StatusFailed))
			return result.Status
		}
		Expect(answer(psActionApply)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(answer(psActionApply, "posh-git")).To(Equal(sdk.StatusInstalled))
		Expect(answer(psActionApply, "posh-git")).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(answer(psActionApply, "posh-git", "missing")).To(Equal(sdk.StatusFailed))
		Expect(answer(psActionApply)).To(Equal(sdk.StatusInstalled), "the configuration is applied by removing a module")
		Expect(env.installed[psEditionCoreKey]).To(BeEmpty())
		Expect(answer(psActionRemove)).To(Equal(sdk.StatusNotInstalled))
	})

	It("doesn't claim a module that is there after an interrupted install", func() {
		editions = editions[:1]
		env.installed[psEditionCoreKey] = []psLocalModule{
			{Name: "LandedMod", Version: "1.0.0", Location: env.userRoots[psEditionCoreKey] + `\LandedMod\1.0.0`},
		}
		Expect(savePSModuleState(&psModuleState{
			Version: psModuleStateVersion,
			Modules: []psModuleRecord{
				{Edition: psEditionCoreKey, Name: "LandedMod", Version: "1.0.0", Status: psStatePending},
				{Edition: psEditionCoreKey, Name: "NeverLanded", Version: "1.0.0", Status: psStatePending},
			},
		})).To(Succeed())

		// The user may have installed LandedMod after the interruption.
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results).To(HaveEach(HaveField("Status", sdk.StatusAlreadyInstalled)))
		Expect(env.installed[psEditionCoreKey]).To(HaveLen(1))

		st, err := loadPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		Expect(st.Modules).To(BeEmpty())
	})

	It("errors on a corrupt state file instead of treating it as empty", func() {
		statePath, err := psModuleStatePath()
		Expect(err).NotTo(HaveOccurred())
		Expect(os.MkdirAll(filepath.Dir(statePath), 0o700)).To(Succeed())
		Expect(os.WriteFile(statePath, []byte("{corrupt"), 0o600)).To(Succeed())

		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("is corrupt")))
	})

	DescribeTable("rejects hostile module names, versions, and repository names before running PowerShell",
		func(settings map[string]any) {
			req := sdktest.NewRequest(psModulesCommand).
				Item(ShellItem{ID: "apply"}).
				Settings(settings).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(env.calls).To(BeEmpty())
		},
		Entry("wildcard module", map[string]any{"powershell_modules": []any{"posh-*"}}),
		Entry("shell injection module", map[string]any{"powershell_modules": []any{"a; calc.exe"}}),
		Entry("traversal module", map[string]any{"powershell_modules": []any{"a..b"}}),
		Entry("wildcard version", map[string]any{"powershell_modules": []any{map[string]any{"name": "posh-git", "version": "1.*"}}}),
		Entry("injection version", map[string]any{"powershell_modules": []any{map[string]any{"name": "posh-git", "version": "1.0; whoami"}}}),
		Entry("wildcard repository", map[string]any{"powershell_repository": "PS*"}),
		Entry("injection repository", map[string]any{"powershell_repository": "PSGallery; evil"}),
	)

	It("decodes single-object and multi-element PowerShell JSON responses", func() {
		single := []byte(`{"modules":{"name":"posh-git","version":"1.1.0","repository":"PSGallery","dependencies":"BaseDep"}}`)
		parsedSingle, err := decodePSJSON[psFindModuleResp](single)
		Expect(err).NotTo(HaveOccurred())
		Expect(parsedSingle.Modules).To(HaveLen(1))
		Expect(parsedSingle.Modules[0].Dependencies).To(Equal(psJSONList[string]{"BaseDep"}))

		many := []byte(`{"modules":[{"name":"A","version":"1.0.0","dependencies":["B","C"]},{"name":"B","version":"2.0.0","dependencies":null}]}`)
		parsedMany, err := decodePSJSON[psFindModuleResp](many)
		Expect(err).NotTo(HaveOccurred())
		Expect(parsedMany.Modules).To(HaveLen(2))
		Expect(parsedMany.Modules[0].Dependencies).To(Equal(psJSONList[string]{"B", "C"}))
		Expect(parsedMany.Modules[1].Dependencies).To(BeEmpty())
	})

	DescribeTable("bounds discovery for local PowerShell previews (#1791)", func(action string) {
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 10 * time.Millisecond
		DeferCleanup(powershell.UseForTest(func(ctx context.Context) ([]powershell.Edition, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}))
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: action}).Build()
		if action == "setup" {
			req = sdktest.NewRequest("setup").Settings(map[string]any{"shell": "powershell"}).Build()
		}
		req.Options.AllowPartial = true
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		desc, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(ctx.Err()).NotTo(HaveOccurred())
		Expect(desc.Partial).To(BeTrue())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Args).To(ContainElement(Or(Equal(action), Equal(psSetupDescribeFlag))))
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring("edition discovery did not finish in time"))))
	}, Entry("remove", "remove"), Entry("empty apply", "apply"), Entry("profile", "setup"))

	DescribeTable("gives source checks the full answer when discovery is slow (#1791)", func(command string, item ShellItem) {
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 10 * time.Millisecond
		DeferCleanup(powershell.UseForTest(func(ctx context.Context) ([]powershell.Edition, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
				return editions, nil
			}
		}))
		req := sdktest.NewRequest(command).Item(item).Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Partial).To(BeFalse())
		Expect(desc.Downloads).To(BeEmpty())
	}, Entry("remove", psModulesCommand, ShellItem{ID: "remove"}), Entry("empty apply", psModulesCommand, ShellItem{ID: "apply"}), Entry("profile", "setup", ShellItem{ID: "powershell"}))

	DescribeTable("keeps dependency outcomes distinct when the gallery stalls (#1791)", func(dep, detail string) {
		editions = editions[:1]
		env.gallery["appmod"] = []psFoundModule{{Name: "AppMod", Version: "1.0.0", Repository: "PSGallery", Dependencies: psJSONList[string]{dep}}}
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 50 * time.Millisecond
		psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
			if strings.Contains(script, "Find-Module") && extractQuotedAfter(script, "Name = ") == "SlowMod" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return env.run(ctx, ed, script)
		}
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: "apply"}).Settings(map[string]any{"powershell_modules": []any{"AppMod", "SlowMod"}}).Build()
		req.Options.AllowPartial = true
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Partial).To(BeTrue())
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring(detail))))
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring("check PowerShell module SlowMod"))))
	}, Entry("known refusal", "Unlisted", "dependency Unlisted is neither installed nor listed"), Entry("pending dependency", "SlowMod", "check PowerShell module AppMod"))

	It("lists each unresolved module once across editions (#1791)", func() {
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 50 * time.Millisecond
		psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
			if strings.Contains(script, "Find-Module") {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return env.run(ctx, ed, script)
		}
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: "apply"}).Settings(map[string]any{"powershell_modules": []any{"SlowMod"}}).Build()
		req.Options.AllowPartial = true
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveExactElements(HaveField("Detail", ContainSubstring("check PowerShell module SlowMod"))))
	})

	It("bounds edition discovery and refuses incomplete source checks (#1791)", func() {
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 10 * time.Millisecond
		DeferCleanup(powershell.UseForTest(func(ctx context.Context) ([]powershell.Edition, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}))
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: "apply"}).Settings(map[string]any{"powershell_modules": []any{"Terminal-Icons"}}).Build()
		req.Options.AllowPartial = true
		desc, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Partial).To(BeTrue())
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring("PowerShell edition discovery"))))
		req.Options.AllowPartial = false
		_, err = sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("download sources")))
	})

	DescribeTable("when the gallery stalls (#1791)", func(partial bool) {
		editions[1].Policy = "Restricted"
		env.installed[psEditionCoreKey] = []psLocalModule{{Name: "OldMod", Version: "0.9.0", Location: env.userRoots[psEditionCoreKey] + `\OldMod\0.9.0`}}
		Expect(savePSModuleState(&psModuleState{Version: psModuleStateVersion, Modules: []psModuleRecord{{Edition: psEditionCoreKey, Name: "OldMod", Version: "0.9.0", Status: psStateInstalled}}})).To(Succeed())
		original := modulePreviewTimeout
		DeferCleanup(func() { modulePreviewTimeout = original })
		modulePreviewTimeout = 50 * time.Millisecond
		var stalled bool
		psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
			if strings.Contains(script, "Find-Module") {
				stalled = true
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return env.run(ctx, ed, script)
		}
		req := sdktest.NewRequest(psModulesCommand).Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"Terminal-Icons", map[string]any{"name": "posh-git", "version": "1.1.0"}}}).Build()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req.Options.AllowPartial = partial
		desc, err := sdktest.DescribeProvider(ctx, plugin, req)
		if !partial {
			Expect(err).To(MatchError(ContainSubstring("download sources")))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(stalled).To(BeTrue())
		Expect(ctx.Err()).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Downloads).To(BeEmpty())
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring("uninstall DevEx-managed PowerShell module OldMod"))))
		Expect(desc.Actions).To(ContainElement(HaveField("Detail", ContainSubstring("Restricted"))))
		for i, name := range []string{"Terminal-Icons", "posh-git"} {
			Expect(desc.Actions[i].Detail).To(And(ContainSubstring("check PowerShell module "+name), ContainSubstring("PSGallery lookup did not finish in time"), Not(ContainSubstring("1.1.0"))))
		}
		Expect(desc.Partial).To(BeTrue())
		Expect(env.installed[psEditionCoreKey]).To(HaveExactElements(HaveField("Name", "OldMod")))
	}, Entry("fails closed for older callers and policy checks", false), Entry("keeps removals and refusals alongside pending modules", true))

	It("lists downloads, actions, removals, and refusals in dry run and describe without writing files", func() {
		editions = editions[:1]
		env.gallery["posh-git"] = []psFoundModule{{Name: "posh-git", Version: "1.1.0", Repository: "PSGallery", SourceLocation: env.repoLocation}}
		env.installed[psEditionCoreKey] = []psLocalModule{
			{Name: "OldMod", Version: "0.9.0", Location: env.userRoots[psEditionCoreKey] + `\OldMod\0.9.0`},
		}
		Expect(savePSModuleState(&psModuleState{
			Version: psModuleStateVersion,
			Modules: []psModuleRecord{{Edition: psEditionCoreKey, Name: "OldMod", Version: "0.9.0", Status: psStateInstalled}},
		})).To(Succeed())
		stateBefore, err := os.ReadFile(filepath.Join(stateDir, "tool-shell", "powershell-modules.json"))
		Expect(err).NotTo(HaveOccurred())

		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			DryRun(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(3))
		for _, res := range resp.Results {
			Expect(res.Status).To(Equal(sdk.StatusPlanned))
		}

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Downloads).To(ContainElement(HaveField("URL", env.repoLocation)))
		Expect(desc.Actions).To(HaveLen(2))

		// State file untouched and no Install-Module/Uninstall-Module ran.
		Expect(os.ReadFile(filepath.Join(stateDir, "tool-shell", "powershell-modules.json"))).To(Equal(stateBefore))
		for _, call := range env.calls {
			Expect(call.script).NotTo(ContainSubstring("Install-Module"))
			Expect(call.script).NotTo(ContainSubstring("Uninstall-Module"))
		}
	})

	It("doesn't load PowerShellGet to find out that the repository is untrusted", func() {
		env.repoPolicy = ""
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			DryRun(true).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("not trusted")))
		for _, call := range env.calls {
			Expect(call.script).NotTo(ContainSubstring("Get-PSRepository"))
			Expect(call.script).NotTo(ContainSubstring("Find-Module"))
		}
	})

	It("returns a clear error on non-Windows when a module list is configured", func() {
		useFakeWindowsPlatform(false)
		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"posh-git"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("only supported on Windows")))
	})
})
