//go:build !windows

package tui

import (
	"context"
	"encoding/json"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func providerApp(name, provider string, packages ...string) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name: name,
		Install: []types.InstallOption{{
			Provider: provider,
			Config:   map[string]any{"packages": packages},
		}},
	}
}

func providerAppWithSources(name, provider string, packages []string, sources []map[string]any) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name: name,
		Install: []types.InstallOption{{
			Provider: provider,
			Config: map[string]any{
				"packages": packages,
				"sources":  sources,
			},
		}},
	}
}

var _ = Describe("Provider-agnostic batching and installed queries", func() {
	var (
		recorded []struct {
			provider string
			req      sdk.Request
		}
		handler func(context.Context, string, sdk.Request) (sdk.Response, error)
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT())
		recorded = nil
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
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
				results = append(results, sdk.Result{Item: env.ID, Status: status})
			}
			return sdk.Response{Results: results}, nil
		}
		orig := runProviderRequest
		runProviderRequest = func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			recorded = append(recorded, struct {
				provider string
				req      sdk.Request
			}{provider: provider, req: req})
			return handler(ctx, provider, req)
		}
		DeferCleanup(func() { runProviderRequest = orig })

		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
	})

	It("batches eligible apt apps into one install request and maps per-item outcomes", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
			providerApp("ripgrep", "apt", "ripgrep"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
					{Item: "jq", Status: sdk.StatusInstalled},
					{Item: "ripgrep", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			return sdk.Response{Results: []sdk.Result{
				{Item: "GitHub CLI", Status: sdk.StatusInstalled},
				{Item: "ripgrep", Status: sdk.StatusFailed, Error: "unable to locate package"},
			}}, errors.New("ripgrep failed")
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.Preinstalled).To(HaveKey("jq"))
		Expect(batch.BatchInstalled).To(HaveKey("GitHub CLI"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("ripgrep"))
		Expect(batch.BatchErrors["ripgrep"]).To(MatchError(ContainSubstring("unable to locate package")))

		// Exactly one is-installed call and one install call.
		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[0].req.Items).To(HaveLen(3))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[1].req.Items).To(HaveLen(2))
		// Provider section (including sources) was forwarded verbatim without CLI inspection.
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"id":"GitHub CLI"`))
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"https://cli.github.com/packages"`))
	})

	It("prepares sources in one add-repository request when a scheduling barrier prevents package batching", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
		}
		apps[0].DependsOn = []string{"jq"}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).To(BeEmpty())

		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(recorded[1].req.Items).To(HaveLen(1))
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"id":"GitHub CLI"`))
	})

	It("queries installed apt apps through one plugin is-installed call", func() {
		apps := []types.CrossPlatformApp{
			providerApp("git", "apt", "git"),
			providerApp("curl", "apt", "curl"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{
				{Item: "git", Status: sdk.StatusInstalled},
				{Item: "curl", Status: sdk.StatusNotInstalled},
			}}, nil
		}

		got := InstalledApps(context.Background(), apps)
		Expect(got).To(Equal(map[string]bool{"git": true}))
		Expect(recorded).To(HaveLen(1))
		Expect(recorded[0].provider).To(Equal("apt"))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
	})
})
