package agentapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

type requestKey struct{}

type readSpy struct {
	types.Repository
	reads  int
	writes int
}

func (s *readSpy) ListApps() ([]types.AppConfig, error) { s.reads++; return s.Repository.ListApps() }
func (s *readSpy) SaveApp(_ types.AppConfig) error      { s.writes++; return errors.New("write forbidden") }
func (s *readSpy) Set(_, _ string) error                { s.writes++; return errors.New("write forbidden") }
func (s *readSpy) AddApp(_ string) error                { s.writes++; return errors.New("write forbidden") }
func (s *readSpy) DeleteApp(_ string) error             { s.writes++; return errors.New("write forbidden") }

var _ = Describe("Read and plan contracts", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var settings config.CrossPlatformSettings
	var repo *readSpy
	BeforeEach(func() {
		viper.Reset()
		settings = config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "base", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"base"}, "options": map[string]any{"uninstall_command": "base"}}}}},
			{Name: "app", Default: true, DependsOn: []string{"base"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"app"}, "options": map[string]any{"uninstall_command": "app"}}}}},
		}}
		repo = &readSpy{Repository: mocks.NewMockRepository()}
	})
	AfterEach(func() { viper.Reset() })
	It("orders dependencies before dependents and states unknown plugin effects", func() {
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"base", "app"}))
		Expect(plan.Apps).To(HaveLen(2))
		Expect(plan.Apps[1].UnknownEffects).To(BeTrue())
		Expect(plan.Apps[1].Plugin).To(Equal("package-manager-apt"))
		Expect(plan.Apps[1].Privileges).To(Equal("unknown"))
		data, err := json.Marshal(plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Valid(data)).To(BeTrue())
		fixture, err := os.ReadFile("testdata/plan.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(MatchJSON(fixture))
	})
	It("uses the execution selection policy for explicit and inline overrides", func() {
		viper.Set("applications", []any{map[string]any{
			"name": "inline",
			"install": []any{map[string]any{
				"provider":  "apt",
				"platforms": []any{"linux"},
				"apt": map[string]any{
					"packages": []any{"inline"},
					"options":  map[string]any{"uninstall_command": "inline"},
				},
			}},
		}})
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(1))
		Expect(apps[0].Name).To(Equal("inline"))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"inline"}))
	})
	It("finds the apt key_file of a listed application in the user's configuration", func() {
		viper.Set("applications", []any{map[string]any{
			"name": "inline",
			"install": []any{map[string]any{"provider": "apt", "platforms": []any{"linux"}, "apt": map[string]any{
				"packages": []any{"inline"},
				"sources":  []any{map[string]any{"name": "vendor", "key_file": "vendor.asc", "key_file_root": "/etc"}},
			}}},
		}})
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(apps[0].Install[0].Config["sources"]).To(Equal([]any{map[string]any{
			"name": "vendor", "key_file": "vendor.asc", "key_file_root": settings.GetUserConfigDir(),
		}}))
	})
	It("encodes an explicitly empty plan and reports unknown selection", func() {
		viper.Set("applications", []any{})
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{})
		Expect(err).NotTo(HaveOccurred())
		data, _ := json.Marshal(plan)
		Expect(data).To(MatchJSON(`{"apps":[],"dependency_order":[],"warnings":[]}`))
		_, err = agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"missing"}})
		Expect(err).To(HaveOccurred())
		Expect(agentapi.APIError(err).Category).To(Equal("invalid_request"))
	})
	It("says what is wrong with a selection or configuration (#434)", func() {
		plan := func(applications any, request agentapi.PlanRequest) *agentapi.Error {
			viper.Reset()
			if applications != nil {
				viper.Set("applications", applications)
			}
			_, err := agentapi.PlanInstall(context.Background(), settings, request)
			Expect(err).To(HaveOccurred())
			return agentapi.APIError(err)
		}
		macOnly := map[string]any{"name": "git", "install": []any{map[string]any{"provider": "brew", "platforms": []any{"macos"}, "brew": map[string]any{"packages": []any{"git"}}}}}

		Expect(plan([]any{macOnly}, agentapi.PlanRequest{})).To(And(
			HaveField("Category", "unsupported_platform"), HaveField("Message", ContainSubstring("app git is not supported on linux"))))
		Expect(plan(nil, agentapi.PlanRequest{Names: []string{"missing"}})).To(And(
			HaveField("Category", "invalid_request"), HaveField("Message", "applications not found: missing")))
		Expect(plan(nil, agentapi.PlanRequest{Categories: []string{"nope"}})).To(And(
			HaveField("Category", "invalid_request"), HaveField("Message", "unknown categories: nope")))
		// The type error quotes the value, which may be a secret.
		Expect(plan("s3cr3t", agentapi.PlanRequest{})).To(And(
			HaveField("Category", "invalid_config"),
			HaveField("Message", And(ContainSubstring("applications must be a list"), Not(ContainSubstring("s3cr3t"))))))
	})

	It("leaves every configured value out of a YAML type error", func() {
		for _, value := range []string{"X`SAMPLESECRET", "`a` into ", "SAMPLE\nSECRET"} {
			var list struct {
				Applications []string `yaml:"applications"`
				Port         int      `yaml:"port"`
			}
			err := yaml.Unmarshal([]byte(fmt.Sprintf("applications: %q\nport: %q\n", value, value)), &list)
			Expect(err).To(HaveOccurred())
			Expect(agentapi.ConfigError(err)).To(MatchError(
				"yaml: unmarshal errors:\n  line 1: cannot unmarshal !!str into []string\n  line 2: cannot unmarshal !!str into int"), value)
		}
	})

	DescribeTable("leaves the value out of other YAML errors", func(body, want string) {
		var out struct {
			Test any      `yaml:"test"`
			List []string `yaml:"list"`
		}
		err := yaml.Unmarshal([]byte(body), &out)
		Expect(err).To(HaveOccurred())
		Expect(agentapi.ConfigError(err)).To(MatchError(And(ContainSubstring(want), Not(ContainSubstring("SAMPLE")))))
	},
		Entry("a tag the value doesn't fit", "test: !!int SAMPLE_SENTINEL_LONG\n", "cannot decode !!str as a !!int"),
		Entry("a tag with a space", "list: !<tag:example.com,2026:my%20tag> SAMPLE_SENTINEL_LONG\n", "into []string"),
		Entry("a mapping before a value", "list: {a: b}\ntest: 1\n", "cannot unmarshal !!map into []string"),
	)

	It("still hides an internal error", func() {
		safe := agentapi.APIError(errors.New("sqlite: /home/me/state.db is locked"))
		Expect(safe).To(And(HaveField("Category", "invalid_request"), HaveField("Message", "invalid_request")))
	})

	It("keeps a cancelled configuration load cancelled", func() {
		Expect(agentapi.APIError(agentapi.ConfigError(context.Canceled)).Category).To(Equal("cancelled"))
	})
	It("redacts hook bodies, download credentials and environment settings without effects", func() {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer server.Close()
		app := &settings.ApplicationOverrides[1]
		app.Install[0].Config["options"].(map[string]any)["url"] = server.URL + "/SECRET"
		app.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "echo SECRET"}}
		viper.Set("api_token", "SECRET")
		before := snapshot(settings.HomeDir)
		effective, err := agentapi.Effective(context.Background(), settings)
		Expect(err).NotTo(HaveOccurred())
		data, _ := json.Marshal(effective)
		Expect(json.Valid(data)).To(BeTrue())
		Expect(string(data)).NotTo(ContainSubstring("SECRET"))
		Expect(string(data)).NotTo(ContainSubstring(server.URL))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{})
		Expect(err).NotTo(HaveOccurred())
		data, _ = json.Marshal(plan)
		Expect(string(data)).NotTo(ContainSubstring("SECRET"))
		Expect(plan.Apps[1].Effects).To(ContainElement("pre_install_hooks"))
		_, err = agentapi.List(context.Background(), repo, settings, agentapi.ListRequest{Kind: "available"})
		Expect(err).NotTo(HaveOccurred())
		_, err = agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{}, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.writes).To(BeZero())
		Expect(calls.Load()).To(BeZero())
		Expect(snapshot(settings.HomeDir)).To(Equal(before))
	})
	It("returns empty discovery arrays with search misses", func() {
		result, err := agentapi.List(context.Background(), repo, settings, agentapi.ListRequest{Kind: "available", Options: agentapi.ListCommandOptions{Search: "missing"}})
		Expect(err).NotTo(HaveOccurred())
		data, _ := json.Marshal(result.Available)
		Expect(data).To(MatchJSON(`[]`))
		result, err = agentapi.List(context.Background(), repo, settings, agentapi.ListRequest{Kind: "installed"})
		Expect(err).NotTo(HaveOccurred())
		data, _ = json.Marshal(result.Installed)
		Expect(data).To(MatchJSON(`[]`))
	})
	It("retains partial status results without leaking plugin error details", func() {
		calls := 0
		ctx := context.WithValue(context.Background(), requestKey{}, "deadline")
		results, err := agentapi.Status(ctx, settings, repo, agentapi.StatusRequest{Names: []string{"base", "app"}}, func(ctx context.Context, app types.AppConfig) (bool, error) {
			Expect(ctx.Value(requestKey{})).To(Equal("deadline"))
			calls++
			if app.Name == "app" {
				return false, errors.New("SECRET credential failure")
			}
			return true, nil
		})
		// The same request context is explicitly forwarded to probes.
		Expect(calls).To(Equal(2))
		Expect(agentapi.APIError(err).Category).To(Equal("partial_failure"))
		Expect(results).To(HaveLen(2))
		Expect(results[0].Installed).To(BeTrue())
		Expect(results[1].Status).To(Equal("error"))
		data, _ := json.Marshal(results)
		Expect(json.Valid(data)).To(BeTrue())
		Expect(string(data)).NotTo(ContainSubstring("SECRET"))
	})
	It("stops all services before accessing dependencies on cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := agentapi.PlanInstall(ctx, settings, agentapi.PlanRequest{})
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		_, err = agentapi.Effective(ctx, settings)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		_, err = agentapi.List(ctx, repo, settings, agentapi.ListRequest{Kind: "available"})
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		_, err = agentapi.Status(ctx, settings, repo, agentapi.StatusRequest{}, nil)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		_, err = agentapi.DetectPlatform(ctx)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(repo.reads).To(BeZero())
	})
})
