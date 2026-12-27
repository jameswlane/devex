//go:build !windows

package tui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	securitypkg "github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Organization policy interactive installation", func() {
	var (
		home, policyPath string
		providerReqs     []sdk.Request
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT())
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		teamDir := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		policyPath = filepath.Join(teamDir, "policy.yaml")
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())

		providerReqs = nil
		orig := runProviderRequest
		runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			providerReqs = append(providerReqs, req)
			results := make([]sdk.Result, 0, len(req.Items))
			for _, raw := range req.Items {
				var env struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &env)
				status := sdk.StatusInstalled
				if req.Command == sdk.CommandIsInstalled {
					status = sdk.StatusNotInstalled
				}
				res := sdk.Result{Item: env.ID, Status: status}
				if req.Command == "add-repository" {
					res.Data = json.RawMessage(`{"lists":"refreshed"}`)
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		}
		DeferCleanup(func() { runProviderRequest = orig })
	})

	writePolicy := func(contents string) {
		Expect(os.WriteFile(policyPath, []byte(contents), 0o600)).To(Succeed())
	}

	It("refuses a denied app before execution and runs an allowed app", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		settings := config.CrossPlatformSettings{HomeDir: home}
		installer := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)

		writePolicy("version: '1'\napplications:\n  deny: [editor]\n")
		Expect(installer.InstallApp(context.Background(), providerApp("editor", "apt", "editor"), settings)).To(MatchError(ContainSubstring("applications.deny")))
		Expect(providerReqs).To(BeEmpty())

		writePolicy("version: '1'\napplications:\n  allow: [editor]\n")
		Expect(installer.InstallApp(context.Background(), providerApp("editor", "apt", "editor"), settings)).To(Succeed())
		Expect(providerReqs).To(HaveLen(1))
		Expect(providerReqs[0].Command).To(Equal(sdk.CommandInstall))
	})

	It("installs and batches nothing without a required plan approval", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		_, public, err := securitypkg.GenerateApprovalKey()
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '1'\napproval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n")
		settings := config.CrossPlatformSettings{HomeDir: home}

		installer := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), settings)
		Expect(installer.InstallApp(context.Background(), providerApp("editor", "apt", "editor"), settings)).To(MatchError(ContainSubstring("requires an approved plan")))
		_, err = PreparePackageBatch(context.Background(), []types.CrossPlatformApp{providerApp("bat", "apt", "bat"), providerApp("jq", "apt", "jq")}, &MockRepository{}, settings)
		Expect(err).To(MatchError(ContainSubstring("requires an approved plan")))
		Expect(providerReqs).To(BeEmpty())
	})

	It("rechecks the plan approval before a source-preparing provider batch starts", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		_, public, err := securitypkg.GenerateApprovalKey()
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '1'\napproval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n")

		// The approval check before batching passed earlier in the run and
		// the approval has since lapsed: no sources call or install starts.
		apps := []types.CrossPlatformApp{providerApp("bat", "apt", "bat"), providerApp("jq", "apt", "jq")}
		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{HomeDir: home})
		DeferCleanup(si.cancel)
		Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(MatchError(ContainSubstring("requires an approved plan")))
		for _, req := range providerReqs {
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
		}
	})

	It("keeps a denied app out of the shared package transaction", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		writePolicy("version: '1'\napplications:\n  deny: [fzf]\n")

		apps := []types.CrossPlatformApp{providerApp("bat", "apt", "bat"), providerApp("fzf", "apt", "fzf"), providerApp("jq", "apt", "jq")}
		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{HomeDir: home})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).NotTo(HaveKey("fzf"))
		Expect(batch.BatchInstalled).To(HaveKey("bat"))
		Expect(batch.BatchInstalled).To(HaveKey("jq"))
		for _, req := range providerReqs {
			for _, item := range req.Items {
				Expect(string(item)).NotTo(ContainSubstring(`"fzf"`))
			}
		}
	})
})
