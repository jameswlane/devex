package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func encodeUTF16LE(text string) []byte {
	units := utf16.Encode([]rune(text))
	buf := make([]byte, 2+len(units)*2)
	buf[0], buf[1] = 0xff, 0xfe
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[2+i*2:], u)
	}
	return buf
}

func useFakeWindowsPlatform(windows bool) {
	prev := isWindows
	isWindows = func() bool { return windows }
	DeferCleanup(func() { isWindows = prev })
}

var _ = Describe("PowerShell profile commands", func() {
	var (
		plugin      *ShellPlugin
		root        string
		coreProfile string
		winProfile  string
		editions    []powershell.Edition
	)

	BeforeEach(func() {
		plugin = NewShellPlugin()
		root = GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), root)
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(root, "data"))
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(root, "state"))
		coreProfile = filepath.Join(root, "OneDrive", "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
		winProfile = filepath.Join(root, "OneDrive", "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
		editions = []powershell.Edition{
			{Name: "PowerShell 7", Program: "pwsh.exe", Version: "7.7.1", Core: true, Profile: coreProfile, Policy: "RemoteSigned"},
			{Name: "Windows PowerShell 5.1", Program: "powershell.exe", Version: "5.1.26100", Core: false, Profile: winProfile, Policy: "RemoteSigned"},
		}
		useFakeWindowsPlatform(true)
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return append([]powershell.Edition(nil), editions...), nil
		}))
	})

	Describe("setup", func() {
		It("writes defaults to every installed edition preserving UTF-16LE encoding and CRLF", func() {
			Expect(os.MkdirAll(filepath.Dir(winProfile), 0o700)).To(Succeed())
			Expect(os.WriteFile(winProfile, encodeUTF16LE("# user 5.1 profile\r\n"), 0o600)).To(Succeed())

			req := sdktest.NewRequest("setup").Settings(map[string]any{"selected_shell": "powershell"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			for _, res := range resp.Results {
				Expect(res.Status).To(Equal(sdk.StatusInstalled))
				Expect(res.Changes).To(HaveLen(1))
			}

			// PowerShell 7 profile created with UTF-8 BOM and defaults.
			exists, coreEntries, err := managed.Read(coreProfile)
			Expect(err).NotTo(HaveOccurred())
			Expect(exists).To(BeTrue())
			Expect(strings.Join(coreEntries, "\n")).To(And(
				ContainSubstring("function ll"),
				ContainSubstring("Get-ChildItem -Force"),
				ContainSubstring("function .."),
				ContainSubstring("function ..."),
				ContainSubstring("Set-PSReadLineOption -HistoryNoDuplicates"),
			))

			// Windows PowerShell 5.1 profile kept its UTF-16LE BOM and user line.
			rawWin, err := os.ReadFile(winProfile)
			Expect(err).NotTo(HaveOccurred())
			Expect(rawWin[:2]).To(Equal([]byte{0xff, 0xfe}))
			exists, winEntries, err := managed.Read(winProfile)
			Expect(err).NotTo(HaveOccurred())
			Expect(exists).To(BeTrue())
			Expect(winEntries).To(Equal(coreEntries))

			// Second run is idempotent.
			resp2, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			for _, res := range resp2.Results {
				Expect(res.Status).To(Equal(sdk.StatusAlreadyInstalled))
				Expect(res.Changes).To(BeEmpty())
			}
		})

		It("writes unblocked editions, rechecks after writing, and errors on blocked editions", func() {
			editions[1].Policy = "Restricted"
			editions[1].Blocked = "PowerShell execution policy Restricted prevents loading the managed profile."

			recheckCount := 0
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				recheckCount++
				return append([]powershell.Edition(nil), editions...), nil
			}))

			req := sdktest.NewRequest("setup").Settings(map[string]any{"shell": "powershell"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(And(
				ContainSubstring("Windows PowerShell 5.1"),
				ContainSubstring(winProfile),
				ContainSubstring("Restricted"),
			))
			Expect(coreProfile).To(BeAnExistingFile())
			Expect(winProfile).NotTo(BeAnExistingFile())
			Expect(recheckCount).To(BeNumerically(">=", 2))

			coreRes, ok := resp.ResultFor("PowerShell 7")
			Expect(ok).To(BeTrue())
			Expect(coreRes.Status).To(Equal(sdk.StatusInstalled))
			winRes, ok := resp.ResultFor("Windows PowerShell 5.1")
			Expect(ok).To(BeTrue())
			Expect(winRes.Status).To(Equal(sdk.StatusFailed))
		})

		It("fails when Recheck reports an edition became blocked after writing", func() {
			calls := 0
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				calls++
				out := append([]powershell.Edition(nil), editions...)
				if calls > 1 {
					out[0].Blocked = "syntax error detected on recheck"
				}
				return out, nil
			}))

			req := sdktest.NewRequest("setup").Settings(map[string]any{"shell": "powershell"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(
				ContainSubstring("PowerShell 7"),
				ContainSubstring(coreProfile),
				ContainSubstring("syntax error detected on recheck"),
			)))
		})

		It("lists every file, every line, and blocked failures in dry run and describe without writing", func() {
			editions[1].Blocked = "PowerShell execution policy Restricted prevents loading the managed profile."

			req := sdktest.NewRequest("setup").Settings(map[string]any{"shell": "powershell"}).DryRun(true).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("Windows PowerShell 5.1"))
			Expect(coreProfile).NotTo(BeAnExistingFile())
			Expect(winProfile).NotTo(BeAnExistingFile())

			coreRes, ok := resp.ResultFor("PowerShell 7")
			Expect(ok).To(BeTrue())
			Expect(coreRes.Status).To(Equal(sdk.StatusPlanned))
			var coreData struct {
				ConfigFile string   `json:"config_file"`
				Lines      []string `json:"lines"`
				DryRun     bool     `json:"dry_run"`
			}
			Expect(json.Unmarshal(coreRes.Data, &coreData)).To(Succeed())
			Expect(coreData.ConfigFile).To(Equal(coreProfile))
			Expect(coreData.DryRun).To(BeTrue())
			Expect(strings.Join(coreData.Lines, "\n")).To(And(
				ContainSubstring("function ll"),
				ContainSubstring("Set-PSReadLineOption -HistoryNoDuplicates"),
			))

			winRes, ok := resp.ResultFor("Windows PowerShell 5.1")
			Expect(ok).To(BeTrue())
			Expect(winRes.Status).To(Equal(sdk.StatusFailed))

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.AlreadySatisfied).To(BeFalse())
			targets := make([]string, 0, len(desc.Actions))
			details := make([]string, 0, len(desc.Actions))
			for _, action := range desc.Actions {
				targets = append(targets, action.Target)
				details = append(details, action.Detail)
			}
			Expect(targets).To(ContainElements(coreProfile, winProfile))
			Expect(strings.Join(details, "\n")).To(And(
				ContainSubstring("function ll"),
				ContainSubstring("failed (blocked)"),
				ContainSubstring("Restricted"),
			))
			Expect(coreProfile).NotTo(BeAnExistingFile())
			Expect(winProfile).NotTo(BeAnExistingFile())
		})

		It("returns a clear error outside Windows", func() {
			useFakeWindowsPlatform(false)
			req := sdktest.NewRequest("setup").Settings(map[string]any{"shell": "powershell"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring("only supported on Windows")))
		})
	})

	Describe("config", func() {
		It("reports each installed edition's profile including UTF-16LE files", func() {
			Expect(os.MkdirAll(filepath.Dir(coreProfile), 0o700)).To(Succeed())
			_, err := managed.Merge(coreProfile, powerShellDefaultEntries())
			Expect(err).NotTo(HaveOccurred())

			Expect(os.MkdirAll(filepath.Dir(winProfile), 0o700)).To(Succeed())
			Expect(os.WriteFile(winProfile, encodeUTF16LE("# only user content\r\n"), 0o600)).To(Succeed())

			req := sdktest.NewRequest("config").Settings(map[string]any{"shell": "powershell"}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))

			coreRes, ok := resp.ResultFor("PowerShell 7")
			Expect(ok).To(BeTrue())
			Expect(coreRes.Status).To(Equal(sdk.StatusInstalled))
			winRes, ok := resp.ResultFor("Windows PowerShell 5.1")
			Expect(ok).To(BeTrue())
			Expect(winRes.Status).To(Equal(sdk.StatusNotInstalled))
		})
	})

	It("answers for the shell given as an argument, as DevEx requires", func() {
		answer := func(command string, dry bool) sdk.ResultStatus {
			GinkgoHelper()
			req := sdktest.NewRequest(command).Item(ShellItem{ID: psShellName, Packages: []string{psShellName}}).DryRun(dry).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			result, _ := resp.ResultFor(psShellName)
			return result.Status
		}
		Expect(answer("config", false)).To(Equal(sdk.StatusNotInstalled))
		Expect(answer("setup", true)).To(Equal(sdk.StatusPlanned))
		Expect(answer("setup", false)).To(Equal(sdk.StatusInstalled))
		Expect(answer("setup", false)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(answer("config", false)).To(Equal(sdk.StatusInstalled))
		Expect(answer("backup", false)).To(Equal(sdk.StatusInstalled))
		Expect(os.Remove(winProfile)).To(Succeed())
		Expect(answer("config", false)).To(Equal(sdk.StatusNotInstalled), "one edition has no DevEx lines")
	})

	Describe("backup", func() {
		It("copies both editions' profiles into separate edition folders without overwriting", func() {
			Expect(os.MkdirAll(filepath.Dir(coreProfile), 0o700)).To(Succeed())
			Expect(os.WriteFile(coreProfile, []byte("# pwsh 7\r\n"), 0o600)).To(Succeed())
			Expect(os.MkdirAll(filepath.Dir(winProfile), 0o700)).To(Succeed())
			Expect(os.WriteFile(winProfile, []byte("# ps 5.1\r\n"), 0o600)).To(Succeed())

			dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Settings(map[string]any{"shell": "powershell"}).DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Settings(map[string]any{"shell": "powershell"}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

			var data struct {
				Shell      string   `json:"shell"`
				BackupPath string   `json:"backup_path"`
				Files      []string `json:"files"`
				Count      int      `json:"count"`
			}
			Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
			Expect(data.Shell).To(Equal("powershell"))
			Expect(data.Count).To(Equal(2))

			coreDst := filepath.Join(data.BackupPath, psCoreBackupDir, "Microsoft.PowerShell_profile.ps1")
			winDst := filepath.Join(data.BackupPath, psDesktopBackupDir, "Microsoft.PowerShell_profile.ps1")
			Expect(data.Files).To(ConsistOf(coreDst, winDst))
			Expect(os.ReadFile(coreDst)).To(Equal([]byte("# pwsh 7\r\n")))
			Expect(os.ReadFile(winDst)).To(Equal([]byte("# ps 5.1\r\n")))
		})
	})

	Describe("switch and non-Windows compatibility", func() {
		It("refuses switch to powershell explaining it is not a login shell on Windows", func() {
			err := plugin.ValidateShell("powershell")
			Expect(err).To(MatchError(And(
				ContainSubstring("invalid shell"),
				ContainSubstring("powershell"),
				ContainSubstring("login shell"),
			)))
		})

		It("does not disturb bash setup when powershell_modules is set on non-Windows", func() {
			useFakeWindowsPlatform(false)
			GinkgoT().Setenv("SHELL", "/bin/bash")
			req := sdktest.NewRequest("setup").Settings(map[string]any{
				"selected_shell":        "bash",
				"powershell_modules":    []any{"posh-git", map[string]any{"name": "Terminal-Icons", "version": "0.11.0"}},
				"powershell_repository": "PSGallery",
			}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Item).To(Equal("bash"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})
	})
})
