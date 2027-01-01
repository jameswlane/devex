package shellrc_test

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	rc "github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	ps "github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	psShell     = "powershell"
	psLine      = "$env:DEMO = 'ready'"
	profileName = "Microsoft.PowerShell_profile.ps1"
)

var _ = Describe("PowerShell hooks", func() {
	var home string
	var editions []ps.Edition
	var hook types.InstallCommand
	var calls int
	BeforeEach(func() {
		DeferCleanup(rc.PinWindowsForTesting(true))
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "")
		Expect(os.Unsetenv("SHELL")).To(Succeed())
		editions = []ps.Edition{
			{Name: "PowerShell 7", Core: true, Profile: filepath.Join(home, "Core", profileName)},
			{Name: "Windows PowerShell 5.1", Profile: filepath.Join(home, "Desktop", profileName)},
		}
		calls = 0
		DeferCleanup(ps.UseForTest(func(context.Context) ([]ps.Edition, error) { calls++; return editions, nil }))
		hook = types.InstallCommand{ShellInit: map[string]string{psShell: psLine}}
	})
	It("selects PowerShell from an unset SHELL and either executable", func(ctx SpecContext) {
		for _, name := range []string{"", "pwsh", "powershell.exe", "C:/Apps/PWSH.EXE"} {
			GinkgoT().Setenv("SHELL", name)
			Expect(rc.SelectedShell(ctx)).To(Equal(psShell))
			Expect(rc.SelectedShell(rc.WithShell(ctx, "bash"))).To(Equal("bash"))
		}
	})
	It("rejects a PowerShell target elsewhere and omits its declarations", func(ctx SpecContext) {
		DeferCleanup(rc.PinWindowsForTesting(false))
		hook.Alias = map[string]string{"ll": "ls"}
		Expect(rc.Declared([]types.InstallCommand{hook}).Init).NotTo(HaveKey(psShell))
		_, err := rc.ApplyHook(rc.WithShell(ctx, psShell), hook)
		Expect(err).To(MatchError(ContainSubstring("unsupported or unset shell")))
		Expect(calls).To(BeZero())
	})
	It("keeps the bash application record byte compatible on Windows", func(ctx SpecContext) {
		hook.Alias = map[string]string{"ll": "ls"}
		Expect(rc.InstallHook(rc.WithShell(ctx, "bash"), "demo", hook)).To(Succeed())
		files, err := filepath.Glob(filepath.Join(records.Dir(home, "shell-lines"), "*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(1))
		Expect(os.ReadFile(files[0])).To(BeEquivalentTo(`{
  "added": {
    "init": {
      "bash": [
        "alias ll='ls'"
      ]
    }
  },
  "registered": false
}`))
		Expect(calls).To(BeZero())
	})
	It("does not claim projected PowerShell aliases from an earlier bash install", func(ctx SpecContext) {
		aliases := types.InstallCommand{Alias: map[string]string{"ll": "ls"}}
		Expect(rc.Register("legacy", rc.Declared([]types.InstallCommand{aliases}))).To(Succeed())
		actions, err := rc.Current("legacy")
		Expect(err).NotTo(HaveOccurred())
		Expect(actions.Init).NotTo(HaveKey(psShell))
		_, err = rc.RemoveActions(ctx, actions, rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls).To(BeZero())
	})
	It("previews the lines each edition will add, preserving user bytes and line endings", func(ctx SpecContext) {
		utf16Bytes := func(text string) []byte {
			var data []byte
			for _, unit := range utf16.Encode([]rune(text)) {
				data = binary.LittleEndian.AppendUint16(data, unit)
			}
			return data
		}
		const original = "\ufeff# Renée\r\n"
		originals := [][]byte{[]byte(original), utf16Bytes(original)}
		for i, e := range editions {
			Expect(os.MkdirAll(filepath.Dir(e.Profile), 0700)).To(Succeed())
			Expect(os.WriteFile(e.Profile, originals[i], 0600)).To(Succeed())
		}
		hook.Alias = map[string]string{"ll": "Get-ChildItem"}
		hook.Path = []string{"~/tools/bin"}
		plan, err := rc.PreviewHook(ctx, hook)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Failures).To(BeEmpty())
		Expect(plan.Actions).To(HaveLen(6))
		for i, e := range editions {
			Expect(os.ReadFile(e.Profile)).To(Equal(originals[i]))
			Expect(os.ReadDir(filepath.Dir(e.Profile))).To(HaveLen(1))
		}
		Expect(records.Dir(home, "shell-profiles")).NotTo(BeADirectory())
		Expect(rc.InstallHook(ctx, "demo", hook)).To(Succeed())
		for i, e := range editions {
			var lines []string
			for _, a := range plan.Actions {
				if a.File == e.Profile && !a.Present {
					lines = append(lines, a.Entry)
				}
			}
			Expect(lines).To(HaveLen(3))
			text := original + strings.Join([]string{managed.Start, managed.Comment, strings.Join(lines, "\r\n"), managed.End, ""}, "\r\n")
			want := []byte(text)
			if i == 1 {
				want = utf16Bytes(text)
			}
			Expect(os.ReadFile(e.Profile)).To(Equal(want))
		}
		again, err := rc.PreviewHook(ctx, hook)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Actions).To(HaveEach(HaveField("Present", true)))
		actions, err := rc.Recorded("demo")
		Expect(err).NotTo(HaveOccurred())
		removed, err := rc.RemoveActions(ctx, actions, rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(2))
		Expect(actions.Matching(removed)).To(Equal(actions))
		for i, e := range editions {
			Expect(os.ReadFile(e.Profile)).To(Equal(originals[i]))
		}
	})
	It("writes both profiles and leaves them byte identical on repeat", func(ctx SpecContext) {
		Expect(rc.InstallHook(ctx, "demo", hook)).To(Succeed())
		for _, e := range editions {
			exists, lines, err := managed.Read(e.Profile)
			Expect(err).NotTo(HaveOccurred())
			Expect(exists).To(BeTrue())
			Expect(lines).To(Equal([]string{psLine}))
		}
		Expect(rc.ApplyHook(ctx, hook)).To(BeFalse())
	})
	It("writes the working edition despite a blocked peer and retries the latter", func(ctx SpecContext) {
		editions[1].Blocked = "Restricted"
		plan, err := rc.PreviewHook(ctx, hook)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Actions).To(HaveExactElements(HaveField("File", editions[0].Profile)))
		Expect(plan.Failures).To(HaveExactElements(And(ContainSubstring(editions[1].Name), ContainSubstring(editions[1].Profile), ContainSubstring("Restricted"))))
		Expect(os.ReadDir(home)).To(BeEmpty())
		Expect(rc.InstallHook(ctx, "demo", hook)).To(MatchError(ContainSubstring("Restricted")))
		Expect(editions[0].Profile).To(BeAnExistingFile())
		Expect(editions[1].Profile).NotTo(BeAnExistingFile())
		editions[1].Blocked = ""
		Expect(rc.InstallHook(ctx, "demo", hook)).To(Succeed())
		Expect(editions[1].Profile).To(BeAnExistingFile())
	})
	It("names every blocked profile and writes none", func(ctx SpecContext) {
		editions[0].Blocked = "AllSigned"
		editions[1].Blocked = "Restricted"
		changed, err := rc.ApplyHook(ctx, hook)
		Expect(changed).To(BeFalse())
		Expect(err).To(MatchError(And(ContainSubstring(editions[0].Profile), ContainSubstring(editions[1].Profile), ContainSubstring("Restricted"), ContainSubstring("AllSigned"))))
		Expect(os.ReadDir(home)).To(BeEmpty())
	})
	It("rechecks newly written profiles and reports a late refusal", func(ctx SpecContext) {
		DeferCleanup(ps.UseForTest(func(context.Context) ([]ps.Edition, error) {
			calls++
			if calls > 1 {
				editions[0].Blocked = "UNC blocked"
			}
			return editions, nil
		}))
		changed, err := rc.ApplyHook(ctx, hook)
		Expect(changed).To(BeTrue())
		Expect(err).To(MatchError(And(ContainSubstring(editions[0].Name), ContainSubstring("UNC blocked"))))
		Expect(calls).To(Equal(3))
		Expect(editions[1].Profile).To(BeAnExistingFile())
	})
	It("rejects an uncallable name only for PowerShell", func(ctx SpecContext) {
		hook.Alias = map[string]string{"1kb": "ls"}
		_, err := rc.PreviewHook(ctx, hook)
		Expect(err).To(MatchError(ContainSubstring("cannot call alias")))
		Expect(rc.InstallHook(ctx, "demo", hook)).To(MatchError(ContainSubstring("cannot call alias")))
		Expect(rc.InstallHook(rc.WithShell(ctx, "bash"), "demo", hook)).To(Succeed())
		Expect(calls).To(BeZero())
	})
	It("checks PATH ignoring slash direction, case and trailing separators", func(ctx SpecContext) {
		GinkgoT().Setenv("PATH", `C:\Other;C:\DEV\Tools\`)
		path := types.InstallCommand{Path: []string{"c:/dev/tools"}}
		Expect(rc.ApplyHook(ctx, path)).To(BeFalse())
		GinkgoT().Setenv("PATH", filepath.Join(home, ".tool", "bin"))
		for _, dir := range []string{"~/.tool/bin", "$home/.tool/bin", "${HOME}/.tool/bin", `$Env:UserProfile\.tool\bin`} {
			Expect(rc.ApplyHook(ctx, types.InstallCommand{Path: []string{dir}})).To(BeFalse(), dir)
		}
		Expect(os.ReadDir(home)).To(BeEmpty())
	})
	It("adds a directory to the edition that lacks it when the other one's profile put it on the PATH", func(ctx SpecContext) {
		path := types.InstallCommand{Path: []string{"~/tools/bin"}}
		editions[1].Blocked = "Restricted"
		Expect(rc.InstallHook(ctx, "demo", path)).To(MatchError(ContainSubstring("Restricted")))
		editions[1].Blocked = ""
		GinkgoT().Setenv("PATH", filepath.Join(home, "tools", "bin"))
		plan, err := rc.PreviewHook(ctx, path)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Actions).To(HaveExactElements(HaveField("Present", true), HaveField("Present", false)))
		Expect(rc.InstallHook(ctx, "demo", path)).To(Succeed())
		_, second, err := managed.Read(editions[1].Profile)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal([]string{plan.Actions[1].Entry}))
	})
	It("removes a retired line and hands over a shared one", func(ctx SpecContext) {
		hook.Alias = map[string]string{"ll": "Get-ChildItem"}
		Expect(rc.InstallHook(ctx, "demo", hook)).To(Succeed())
		old, err := rc.Current("demo")
		Expect(err).NotTo(HaveOccurred())
		next := types.InstallCommand{ShellInit: map[string]string{psShell: "$env:NEXT = 1"}}
		add, err := rc.NewHook(next, old)
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.InstallHook(ctx, "demo", add)).To(Succeed())
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("other")).To(Succeed())
		removed, err := rc.Take(ctx, repo, rc.TakeOptions{Name: "demo", Remove: old, Keep: rc.Declared([]types.InstallCommand{next}), Resolve: func(string) (rc.Actions, error) {
			return rc.Declared([]types.InstallCommand{{Alias: hook.Alias}}), nil
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(2))
		Expect(removed).To(HaveEach(HaveField("Entries", []string{psLine})))
		shared, err := rc.Current("other")
		Expect(err).NotTo(HaveOccurred())
		Expect(shared.Init[psShell]).To(HaveExactElements(ContainSubstring("function ll")))
		removed, err = rc.RemoveActions(ctx, shared, rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(HaveLen(2))
		for _, e := range editions {
			_, lines, err := managed.Read(e.Profile)
			Expect(err).NotTo(HaveOccurred())
			Expect(lines).To(Equal([]string{next.ShellInit[psShell]}))
		}
	})
	It("finds old and moved profiles despite a blocked policy and fails visibly when discovery fails", func(ctx SpecContext) {
		path := types.InstallCommand{Path: []string{"~/old/bin"}}
		Expect(rc.InstallHook(ctx, "demo", path)).To(Succeed())
		actions, err := rc.Current("demo")
		Expect(err).NotTo(HaveOccurred())
		failure := errors.New("cannot ask the host")
		restore := ps.UseForTest(func(context.Context) ([]ps.Edition, error) { return nil, failure })
		_, err = rc.RemoveActions(ctx, actions, rc.Actions{}, false)
		restore()
		Expect(err).To(MatchError(failure))
		old := editions[0].Profile
		moved := filepath.Join(home, "OneDrive", profileName)
		Expect(os.MkdirAll(filepath.Dir(moved), 0700)).To(Succeed())
		Expect(os.Rename(old, moved)).To(Succeed())
		editions[0].Profile = moved
		editions[1].Profile = filepath.Join(home, "Elsewhere", profileName)
		editions[0].Blocked = "Restricted"
		removed, err := rc.RemoveActions(ctx, actions, rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(ConsistOf(HaveField("Path", moved), HaveField("Path", filepath.Join(home, "Desktop", profileName))))
	})
	It("refuses recorded non-profile paths and directories", func(ctx SpecContext) {
		for _, path := range []string{filepath.Join(home, "other.ps1"), filepath.Join(home, "bad", profileName)} {
			Expect(os.MkdirAll(path, 0700)).To(Succeed())
			Expect(records.Save(home, records.Dir(home, "shell-profiles"), psShell, []string{path})).To(Succeed())
			_, err := rc.RemoveActions(ctx, rc.Actions{Dirs: []string{"~/bin"}}, rc.Actions{}, false)
			Expect(err).To(HaveOccurred())
		}
	})
	It("reports a failed query", func(ctx SpecContext) {
		failure := errors.New("host failed")
		DeferCleanup(ps.UseForTest(func(context.Context) ([]ps.Edition, error) { return nil, failure }))
		_, err := rc.ApplyHook(ctx, hook)
		Expect(err).To(MatchError(failure))
	})
	It("does not query for bash-only hooks or an unrelated uninstall", func(ctx SpecContext) {
		bash := types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=1"}}
		Expect(rc.ApplyHook(ctx, bash)).To(BeFalse())
		_, err := rc.RemoveActions(ctx, rc.Declared([]types.InstallCommand{{Alias: map[string]string{"ll": "ls"}, Path: []string{"~/bin"}}}), rc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls).To(BeZero())
	})
})
