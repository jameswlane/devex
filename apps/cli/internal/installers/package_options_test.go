package installers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

type v2ProcessExecutor struct{ path string }

// RunPlugin executes the compiled v2 plugin binary directly via os/exec so an
// active sdktest.NewRecorder intercepts commands run by the plugin subprocess
// (brew, snap, ...) rather than the plugin binary itself.
func (executor v2ProcessExecutor) RunPlugin(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
	if req.APIVersion == 0 {
		req.APIVersion = sdk.APIVersion
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return sdk.Response{}, fmt.Errorf("marshal request: %w", err)
	}
	runDir, err := os.MkdirTemp("", "devex-v2-bin-*")
	if err != nil {
		return sdk.Response{}, fmt.Errorf("create run dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(runDir) }()

	reqPath := filepath.Join(runDir, "request.json")
	respPath := filepath.Join(runDir, "events.ndjson")
	if err := os.WriteFile(reqPath, reqBytes, 0o600); err != nil {
		return sdk.Response{}, fmt.Errorf("write request: %w", err)
	}
	if err := os.WriteFile(respPath, nil, 0o600); err != nil {
		return sdk.Response{}, fmt.Errorf("create response file: %w", err)
	}

	output, runErr := exec.CommandContext(ctx, executor.path, "--request", reqPath, "--response", respPath).CombinedOutput()
	file, openErr := os.Open(respPath)
	if openErr != nil {
		if runErr != nil {
			return sdk.Response{}, fmt.Errorf("plugin failed: %w: %s", runErr, strings.TrimSpace(string(output)))
		}
		return sdk.Response{}, openErr
	}
	defer func() { _ = file.Close() }()

	resp, parseErr := sdk.ParseEvents(file, nil)
	if parseErr != nil {
		return resp, parseErr
	}
	if runErr != nil {
		if respErr := resp.Err(); respErr != nil {
			return resp, respErr
		}
		return resp, fmt.Errorf("plugin failed: %w: %s", runErr, strings.TrimSpace(string(output)))
	}
	return resp, resp.Err()
}

func buildPluginBinary(ctx context.Context, pluginDir, name string) string {
	path := testhelper.Executable(testhost.TempDir(GinkgoT()), name)
	build := exec.CommandContext(ctx, "go", "build", "-o", path, ".")
	build.Dir = pluginDir
	if hostHomeDir != "" {
		// Preserve the host's Go caches so BeforeEach's temp HOME doesn't re-download
		// read-only module cache trees into GinkgoT().TempDir().
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "HOME="+hostHomeDir)
		build.Env = env
	} else {
		build.Env = append(os.Environ(), "GOFLAGS="+os.Getenv("GOFLAGS")+" -modcacherw")
	}
	output, err := build.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	return path
}

var _ = Describe("Typed package installation", func() {
	It("carries legacy and structured definitions through the real Snap plugin to native argv", func() {
		if runtime.GOOS != "linux" {
			// The Snap plugin elevates through the host's native privilege
			// adapter (macOS admin dialog or Windows UAC), not the recorder's
			// fake sudo (#428). Linux CI covers this spec.
			Skip("the Snap plugin subprocess requires Linux sudo elevation")
		}
		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-snap", "snap-plugin")
		recorder := sdktest.NewRecorder(GinkgoT(), "snap")
		installer := &PluginBasedInstaller{method: "snap", pluginBootstrap: v2ProcessExecutor{path: path}, ctx: context.Background()}

		Expect(installer.Install("sudo snap install nvim --classic", nil)).To(Succeed())
		Expect(installer.InstallPackages(context.Background(), "", []string{"nvim", "ghostty"}, []string{"--classic"})).To(Succeed())
		Expect(installer.InstallPackages(context.Background(), `nvim --channel "latest/edge"`, nil, nil)).To(Succeed())

		Expect(recorder.Calls("snap")).To(HaveLen(3))
		calls := recorder.Calls("snap")
		Expect(calls[0].Args).To(Equal([]string{"install", "--classic", "nvim"}))
		Expect(calls[1].Args).To(Equal([]string{"install", "--classic", "nvim", "ghostty"}))
		Expect(calls[2].Args).To(Equal([]string{"install", "--channel=latest/edge", "nvim"}))
	})

	DescribeTable("encodes structured v2 package requests without losing identifiers or option values",
		func(method, command string, packages, options, wantPackages []string, wantOptions map[string]any, wantScope string) {
			executor := &recordingPluginExecutor{}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}
			Expect(installer.InstallPackages(context.Background(), command, packages, options)).To(Succeed())
			Expect(executor.name).To(Equal("package-manager-" + method))
			Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
			Expect(executor.req.Options.Scope).To(Equal(wantScope))
			items := decodePackagesItems(executor.req)
			Expect(items).To(HaveLen(len(wantPackages)))
			for i, pkg := range wantPackages {
				Expect(items[i].ID).To(Equal(pkg))
				Expect(items[i].Packages).To(Equal([]string{pkg}))
				if wantOptions == nil {
					Expect(items[i].Options).To(BeEmpty())
				} else {
					Expect(items[i].Options).To(Equal(wantOptions))
				}
			}
		},
		Entry("legacy Snap classic", "snap", "sudo snap install nvim --classic", nil, nil, []string{"nvim"}, map[string]any{"classic": true}, ""),
		Entry("multiple identifiers", "snap", "", []string{"nvim", "ghostty"}, []string{"--classic"}, []string{"nvim", "ghostty"}, map[string]any{"classic": true}, ""),
		Entry("separate channel value", "snap", `nvim --channel "latest/edge"`, nil, nil, []string{"nvim"}, map[string]any{"channel": "latest/edge"}, ""),
		Entry("literal option value", "snap", "", []string{"nvim"}, []string{"--channel", `track with spaces;$(literal)'"`}, []string{"nvim"}, map[string]any{"channel": `track with spaces;$(literal)'"`}, ""),
		Entry("literal backslashes", "deb", `"C:\Program Files\archive.deb"`, nil, nil, []string{`C:\Program Files\archive.deb`}, nil, ""),
		Entry("quoted archive", "deb", `sudo apt install "./archive with spaces.deb"`, nil, nil, []string{"./archive with spaces.deb"}, nil, ""),
		Entry("typed manager name is a package", "apt", "", []string{"apt", "sudo"}, nil, []string{"apt", "sudo"}, nil, ""),
		Entry("winget package ID", "winget", "Anthropic.ClaudeCode", nil, nil, []string{"Anthropic.ClaudeCode"}, nil, ""),
		Entry("winget machine scope", "winget", "", []string{"Docker.DockerDesktop"}, []string{"--scope=machine"}, []string{"Docker.DockerDesktop"}, map[string]any{"scope": "machine"}, "machine"),
	)

	DescribeTable("passes one winget source for plain and structured installs", func(flags []string) {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		packages := []string{"Docker.DockerDesktop"}
		req, err := PackageInstallRequest("winget", "", packages, flags)
		Expect(err).NotTo(HaveOccurred())
		want := map[string]any{"source": "Private Apps"}
		Expect(decodePackagesItems(req)[0].Options).To(Equal(want))
		config := types.ProviderConfig(packages, map[string]any{"flags": flags})
		config["leave_terms"] = true
		app := types.CrossPlatformApp{Name: "Docker", Install: []types.InstallOption{{Provider: "winget", Config: config}}}
		req, err = BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
		Expect(err).NotTo(HaveOccurred())
		const item = `{"id":"Docker","packages":["Docker.DockerDesktop"],"options":{"source":"Private Apps"},"leave_terms":true}`
		Expect(req.Items[0]).To(MatchJSON(item))
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "winget", pluginBootstrap: executor}
		_, _ = installer.IsInstalledItem("Docker", config)
		Expect(executor.req.Items).To(HaveExactElements(MatchJSON(item)))
		_, _ = installer.UninstallItem(context.Background(), "Docker", config)
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(executor.req.Items).To(HaveExactElements(MatchJSON(item)))
	}, Entry("long", []string{"--source", "Private Apps"}), Entry("inline", []string{"--source=Private Apps"}),
		Entry("short", []string{"-s", "Private Apps"}), Entry("short inline", []string{"-s=Private Apps"}),
		Entry("mixed case", []string{"--Source=Private Apps"}))

	DescribeTable("rejects malformed requests before execution", func(command string, packages, options []string) {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "snap", pluginBootstrap: executor}
		Expect(installer.InstallPackages(context.Background(), command, packages, options)).To(HaveOccurred())
		Expect(executor.calls).To(BeZero())
	},
		Entry("missing channel value", "nvim --channel", nil, nil),
		Entry("unknown option", "nvim --unknown", nil, nil),
		Entry("boolean value", "nvim --classic=true", nil, nil),
		Entry("ambiguous representations", "nvim", []string{"ghostty"}, nil),
		Entry("flag as identifier", "", []string{"--classic"}, nil),
		Entry("empty identifier", "", []string{""}, nil),
		Entry("executable without verb", "snap nvim", nil, nil),
		Entry("sudo without verb", "sudo snap nvim", nil, nil),
		Entry("unterminated quote", `nvim --channel "edge`, nil, nil),
		Entry("manager without packages", "sudo snap install", nil, nil),
		Entry("empty request", "", nil, nil),
	)

	It("uses only identifiers for structured discovery and removal", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor}
		app := types.AppConfig{InstallMethod: "apt", Packages: []string{"apt", "sudo"}}
		installed, err := installer.IsInstalled(app.PackageQueryCommand())
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(itemIDs(executor.req)).To(Equal([]string{"apt", "sudo"}))
		Expect(installer.Uninstall(app.PackageQueryCommand(), nil)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(itemIDs(executor.req)).To(Equal([]string{"apt", "sudo"}))
	})

	It("preserves Snap options in shipped neovim and ghostty definitions", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "snap", pluginBootstrap: executor}
		count := 0
		for _, name := range []string{"neovim", "ghostty"} {
			data, err := os.ReadFile(filepath.Join("../../config/applications/development", name+".yaml"))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())
			for _, opt := range app.Install {
				if opt.Provider != "snap" {
					continue
				}
				Expect(installer.InstallPackages(context.Background(), "", opt.Packages(), opt.Flags())).To(Succeed())
				items := decodePackagesItems(executor.req)
				Expect(items).NotTo(BeEmpty())
				Expect(items[0].Options).To(HaveKeyWithValue("classic", true))
				Expect(items[0].ID).NotTo(Equal("snap"))
				Expect(items[0].ID).NotTo(Equal("sudo"))
				count++
			}
		}
		Expect(count).To(BeNumerically(">=", 2))
	})
})
