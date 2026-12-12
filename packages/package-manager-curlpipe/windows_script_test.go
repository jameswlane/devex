package main_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Windows PowerShell script execution (#961)", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *main.CurlpipePlugin
	)

	BeforeEach(func() {
		DeferCleanup(main.SetTargetOS("windows"))
		recorder = sdktest.NewRecorder(GinkgoT(), "curl", "powershell.exe", "bash")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin = main.NewCurlpipePlugin()
	})

	It("drops a PSModulePath inherited from PowerShell 7 before powershell.exe runs", func() {
		GinkgoT().Setenv("PSModulePath", `C:\Program Files\PowerShell\7\Modules`)
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
				URL:              "https://mise.run/powershell",
				InstalledBinary:  "mise",
			}).
			Build()

		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
		_, inherited := os.LookupEnv("PSModulePath")
		Expect(inherited).To(BeFalse())
	})

	It("saves the script with a .ps1 suffix and runs powershell.exe at user scope", func() {
		const scriptURL = "https://mise.run/powershell"
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
				URL:              scriptURL,
				InstalledBinary:  "mise",
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		curlCalls := recorder.Calls("curl")
		Expect(curlCalls).To(HaveLen(1))
		Expect(curlCalls[0].Args).To(HaveLen(5))
		scriptPath := curlCalls[0].Args[2]
		Expect(scriptPath).To(HaveSuffix(".ps1"))
		Expect(curlCalls).To(Equal([]sdktest.Call{
			{Args: []string{"-fsSL", "-o", scriptPath, "--", scriptURL}},
		}))

		Expect(recorder.Calls("powershell.exe")).To(Equal([]sdktest.Call{
			{
				Args: []string{
					"-NoProfile",
					"-NonInteractive",
					"-ExecutionPolicy", "Bypass",
					"-File", scriptPath,
				},
				ElevationRequested: false,
			},
		}))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("keeps URL allowlist and SHA256 verification identical on Windows", func() {
		untrusted := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "untrusted"},
				URL:              "https://untrusted.example/install.ps1",
			}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, untrusted)
		Expect(err).To(MatchError(ContainSubstring("untrusted domain")))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())

		body := []byte("Write-Host 'install mise'\n")
		digest := fmt.Sprintf("%x", sha256.Sum256(body))
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				Expect(os.WriteFile(args[2], body, 0o600)).To(Succeed())
			}
			return original(ctx, name, args...)
		}

		badDigestReq := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
				URL:              "https://mise.run/powershell",
				Verification:     sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("wrong")))},
			}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, badDigestReq)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())

		goodDigestReq := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
				URL:              "https://mise.run/powershell",
				Verification:     sdk.ArtifactVerification{SHA256: digest},
			}).
			Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, goodDigestReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
	})

	It("runs ExecuteScriptFromURL through powershell.exe with a .ps1 temp file on Windows", func() {
		body := []byte("Write-Host 'hello'\n")
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				Expect(os.WriteFile(args[2], body, 0o600)).To(Succeed())
			}
			return original(ctx, name, args...)
		}

		Expect(plugin.ExecuteScriptFromURL(context.Background(), "https://mise.run/powershell")).To(Succeed())
		curlCalls := recorder.Calls("curl")
		Expect(curlCalls).To(HaveLen(1))
		scriptPath := curlCalls[0].Args[2]
		Expect(scriptPath).To(HaveSuffix(".ps1"))
		Expect(recorder.Calls("powershell.exe")).To(Equal([]sdktest.Call{
			{
				Args: []string{
					"-NoProfile",
					"-NonInteractive",
					"-ExecutionPolicy", "Bypass",
					"-File", scriptPath,
				},
				ElevationRequested: false,
			},
		}))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("refuses to hand a POSIX .sh script to PowerShell on Windows", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "claude"},
				URL:              "https://claude.ai/install.sh",
			}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("cannot run under PowerShell on Windows")))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})

	It("refuses to hand a PowerShell .ps1 script to bash on Linux", func() {
		DeferCleanup(main.SetTargetOS("linux"))
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "win-tool"},
				URL:              "https://mise.run/install.ps1",
			}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("cannot run under bash on linux")))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("detects mise.exe in ~/.local/bin on Windows for is-installed", func() {
		home := os.Getenv("HOME")
		binDir := filepath.Join(home, ".local", "bin")
		Expect(os.MkdirAll(binDir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(binDir, "mise.exe"), nil, 0o644)).To(Succeed())

		req := sdktest.NewRequest(sdk.CommandIsInstalled).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
				URL:              "https://mise.run/powershell",
				InstalledBinary:  "mise",
			}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "mise", Status: sdk.StatusInstalled}}))
	})

	It("keeps Linux execution on bash with a .sh temp file", func() {
		DeferCleanup(main.SetTargetOS("linux"))
		const scriptURL = "https://claude.ai/install.sh"
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "claude"},
				URL:              scriptURL,
			}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		curlCalls := recorder.Calls("curl")
		Expect(curlCalls).To(HaveLen(1))
		scriptPath := curlCalls[0].Args[2]
		Expect(scriptPath).To(HaveSuffix(".sh"))
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{scriptPath}, ElevationRequested: false}}))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})
})
