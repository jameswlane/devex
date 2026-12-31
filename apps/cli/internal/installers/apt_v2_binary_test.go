package installers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var hostHomeDir, _ = os.UserHomeDir()

var _ = Describe("APT v2 plugin binary end-to-end transport", func() {
	It("runs the compiled package-manager-apt binary over the v2 request/response file transport", func(ctx SpecContext) {
		_, source, _, ok := runtime.Caller(0)
		Expect(ok).To(BeTrue())
		repoRoot := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
		aptDir := filepath.Join(repoRoot, "packages/package-manager-apt")

		pluginDir := testhost.TempDir(GinkgoT())
		binPath := testhelper.Executable(pluginDir, "devex-plugin-package-manager-apt")
		buildCmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
		buildCmd.Dir = aptDir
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
			buildCmd.Env = env
		}
		out, err := buildCmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))

		mgr := sdk.NewExecutableManager(pluginDir)

		plugins := mgr.ListPluginsWithContext(ctx)
		info, exists := plugins["package-manager-apt"]
		Expect(exists).To(BeTrue())
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"apt"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		// Batch dry-run install over real file transport.
		// A pre-install hook can populate lists, so this transport test never
		// depends on which packages the host knows.
		req, err := buildPackageRequest(sdk.CommandInstall, []string{"git", "ripgrep"}, nil)
		Expect(err).NotTo(HaveOccurred())
		req.Options.DryRun = true
		resp, err := mgr.Run(ctx, "package-manager-apt", req, sdk.PluginRunOptions{Env: []string{"DEVEX_PRE_INSTALL_HOOKS=1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("git"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Item).To(Equal("ripgrep"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))

		// Describe over real file transport.
		desc, err := mgr.DescribePlugin(ctx, "package-manager-apt", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))

		// Built-in schema command over real file transport.
		schemaResp, err := mgr.Run(ctx, "package-manager-apt", sdk.NewRequest(sdk.CommandSchema), sdk.PluginRunOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(schemaResp.Results).NotTo(BeEmpty())

		// --schema CLI flag emits x-devex-source annotations for uri and key_url.
		schemaOut, err := exec.CommandContext(ctx, binPath, "--schema").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(schemaOut))
		Expect(string(schemaOut)).To(ContainSubstring(`"x-devex-source": "repository"`))
		Expect(string(schemaOut)).To(ContainSubstring(`"x-devex-source": "key"`))

		// Plugin refuses requests with mismatched api_version.
		badReq := sdk.NewRequest(sdk.CommandIsInstalled)
		badReq.APIVersion = sdk.APIVersion + 1
		_, err = mgr.Run(context.Background(), "package-manager-apt", badReq, sdk.PluginRunOptions{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("API version"))
	})
})
