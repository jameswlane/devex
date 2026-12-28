package main_test

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"slices"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Script install_env", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *main.CurlpipePlugin
		bashCmds []*exec.Cmd
		curlCmds []*exec.Cmd
	)

	cmdEnv := func(cmd *exec.Cmd) []string {
		if cmd.Env != nil {
			return cmd.Env
		}
		return os.Environ()
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "curl", "bash")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		for _, name := range []string{"CONFIGURE", "Z_MODE"} {
			GinkgoT().Setenv(name, "") // restores the caller's value afterwards
			Expect(os.Unsetenv(name)).To(Succeed())
		}
		plugin = main.NewCurlpipePlugin()
		bashCmds = nil
		curlCmds = nil

		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := original(ctx, name, args...)
			switch name {
			case "bash":
				bashCmds = append(bashCmds, cmd)
			case "curl":
				curlCmds = append(curlCmds, cmd)
			}
			return cmd
		}
	})

	It("passes install_env to bash at user scope without leaking to curl, DevEx, or another item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Items(
				main.CurlpipeItem{
					DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
					URL:              "https://claude.ai/install.sh",
					InstallEnv: map[string]string{
						"Z_MODE":    "quiet",
						"CONFIGURE": "false",
					},
				},
				main.CurlpipeItem{
					DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
					URL:              "https://mise.run",
				},
			).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))

		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(HaveLen(2))
		Expect(recorder.Calls("bash")[0].ElevationRequested).To(BeFalse())
		Expect(recorder.Calls("bash")[1].ElevationRequested).To(BeFalse())

		Expect(bashCmds).To(HaveLen(2))
		firstEnv := cmdEnv(bashCmds[0])
		Expect(firstEnv).To(ContainElements("CONFIGURE=false", "Z_MODE=quiet"))
		Expect(slices.Index(firstEnv, "CONFIGURE=false")).To(BeNumerically("<", slices.Index(firstEnv, "Z_MODE=quiet")))

		secondEnv := cmdEnv(bashCmds[1])
		Expect(secondEnv).NotTo(ContainElement("CONFIGURE=false"))
		Expect(secondEnv).NotTo(ContainElement("Z_MODE=quiet"))

		Expect(curlCmds).To(HaveLen(2))
		for _, cmd := range curlCmds {
			Expect(cmdEnv(cmd)).NotTo(ContainElement("CONFIGURE=false"))
			Expect(cmdEnv(cmd)).NotTo(ContainElement("Z_MODE=quiet"))
		}
		_, leakedConfigure := os.LookupEnv("CONFIGURE")
		_, leakedMode := os.LookupEnv("Z_MODE")
		Expect(leakedConfigure).To(BeFalse())
		Expect(leakedMode).To(BeFalse())
	})

	It("carries install_env across sudo at system scope in sorted order", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
				URL:              "https://get.docker.com",
				InstallEnv: map[string]string{
					"Z_MODE":    "quiet",
					"CONFIGURE": "false",
				},
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		curlCalls := recorder.Calls("curl")
		Expect(curlCalls).To(HaveLen(1))
		scriptPath := curlCalls[0].Args[2]

		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
			{
				Args:               []string{"-n", "CONFIGURE=false", "Z_MODE=quiet", "--", "bash", scriptPath},
				ElevationRequested: false,
			},
		}))
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{
			{Args: []string{scriptPath}, ElevationRequested: true},
		}))
		Expect(curlCmds).To(HaveLen(1))
		Expect(cmdEnv(curlCmds[0])).NotTo(ContainElement("CONFIGURE=false"))
	})

	It("puts install_env on the command line at system scope on macOS, whose administrator prompt drops the environment", func() {
		defer main.SetTargetOS("darwin")()
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
				URL:              "https://get.docker.com",
				InstallEnv:       map[string]string{"CONFIGURE": "false"},
			}).
			Build()

		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		scriptPath := recorder.Calls("curl")[0].Args[2]
		Expect(recorder.Calls("sudo")).To(HaveLen(1))
		args := recorder.Calls("sudo")[0].Args
		Expect(args[slices.Index(args, "--"):]).To(Equal([]string{"--", "env", "CONFIGURE=false", "bash", scriptPath}))
	})

	It("passes install_env on upgrade", func() {
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Scope("user").
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
				URL:              "https://claude.ai/install.sh",
				InstallEnv:       map[string]string{"CONFIGURE": "false"},
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(bashCmds).To(HaveLen(1))
		Expect(cmdEnv(bashCmds[0])).To(ContainElement("CONFIGURE=false"))
	})

	It("rejects invalid install_env names and values naming the item", func() {
		invalid := []map[string]string{
			{"": "false"},
			{"1BAD": "false"},
			{"BAD-NAME": "false"},
			{"BAD=NAME": "false"},
			{"CONFIGURE": "bad\x00value"},
			{"CONFIGURE": "line1\nline2"},
			{"CONFIGURE": "line1\rline2"},
		}
		for _, env := range invalid {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Scope("user").
				Item(main.CurlpipeItem{
					DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
					URL:              "https://claude.ai/install.sh",
					InstallEnv:       env,
				}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(And(ContainSubstring("goose"), ContainSubstring("install_env"))))
		}
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("rejects install_env on a release archive", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.CurlpipeItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "lazygit"},
				URL:              "https://github.com/jesseduffield/lazygit/releases/download/v0.66.3/lazygit_0.66.3_linux_x86_64.tar.gz",
				Destination:      "/usr/local/bin",
				Verification:     sdk.ArtifactVerification{SHA256: "0a23f429a95f0d09db298b3c291536d818de066aa5a85c255806f0490ff6656b"},
				InstallEnv:       map[string]string{"CONFIGURE": "false"},
			}).
			Build()

		_, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(ContainSubstring("lazygit"), ContainSubstring("install_env"), ContainSubstring("archive"))))

		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(And(ContainSubstring("lazygit"), ContainSubstring("install_env"), ContainSubstring("archive"))))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("shows install_env in describe and dry-run output and leaves plain items unchanged", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			DryRun(true).
			Items(
				main.CurlpipeItem{
					DownloadItemBase: sdk.DownloadItemBase{ID: "goose"},
					URL:              "https://claude.ai/install.sh",
					InstallEnv: map[string]string{
						"Z_MODE":    "quiet",
						"CONFIGURE": "false",
					},
				},
				main.CurlpipeItem{
					DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
					URL:              "https://mise.run",
				},
			).
			Build()

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Detail).To(Equal("Download and execute install script from https://claude.ai/install.sh with CONFIGURE=false Z_MODE=quiet"))
		Expect(desc.Actions[1].Detail).To(Equal("Download and execute install script from https://mise.run"))

		var dryRunErr error
		stdout := sdktest.CaptureStdout(GinkgoT(), func() {
			_, dryRunErr = sdktest.RunProvider(context.Background(), plugin, req)
		})
		Expect(dryRunErr).NotTo(HaveOccurred())
		Expect(stdout).To(ContainSubstring("[DRY RUN] Would install goose from: https://claude.ai/install.sh with CONFIGURE=false Z_MODE=quiet\n"))
		Expect(stdout).To(ContainSubstring("[DRY RUN] Would install mise from: https://mise.run\n"))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	It("declares install_env in the schema with string values and key pattern", func() {
		doc := plugin.Schema()
		itemProps := doc["properties"].(map[string]any)["item"].(map[string]any)["properties"].(map[string]any)
		Expect(itemProps).To(HaveKey("install_env"))
		field := itemProps["install_env"].(map[string]any)
		Expect(field).To(HaveKeyWithValue("type", "object"))
		Expect(field).To(HaveKeyWithValue("additionalProperties", map[string]any{"type": "string"}))
		Expect(field).To(HaveKeyWithValue("propertyNames", map[string]any{"pattern": "^[A-Za-z_][A-Za-z0-9_]*$"}))
		Expect(field["description"]).NotTo(BeEmpty())

		pattern := field["propertyNames"].(map[string]any)["pattern"].(string)
		re, err := regexp.Compile(pattern)
		Expect(err).NotTo(HaveOccurred())
		Expect(re.MatchString("CONFIGURE")).To(BeTrue())
		Expect(re.MatchString("_foo_1")).To(BeTrue())
		Expect(re.MatchString("1BAD")).To(BeFalse())
		Expect(re.MatchString("BAD-NAME")).To(BeFalse())
	})
})
