package main

import (
	"context"
	"errors"
	"os/user"
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"
	. "github.com/onsi/gomega"
)

func runSystemCommand(plugin *SystemSetupPlugin, command string, settings map[string]any, items ...SystemItem) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if len(settings) > 0 {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

func TestSystemSetup(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "System setup suite")
}

var _ = ReportAfterSuite("no cleanup panics on skipped specs", func(report Report) {
	for _, spec := range report.SpecReports {
		if spec.State.Is(types.SpecStateSkipped) {
			Expect(spec.AdditionalFailures).To(BeEmpty(), "skipped spec %q panicked or failed during cleanup", spec.FullText())
		}
	}
})

type recordingPrivilegeAdapter struct {
	plans []sdk.ExecutionPlan
	err   error
}

func (a *recordingPrivilegeAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	a.plans = append(a.plans, plan)
	return a.err
}

var _ = Describe("macOS operation authorization", func() {
	var (
		plugin      *SystemSetupPlugin
		finder      string
		adapter     *recordingPrivilegeAdapter
		oldAdapter  sdk.PrivilegeAdapter
		oldResolver func() sdk.PrivilegeResolver
	)

	BeforeEach(func() {
		isolateHome()
		GinkgoT().Setenv("DEVEX_STATE_DIR", GinkgoT().TempDir())
		finder = "NO"
		plugin = NewSystemSetupPlugin()
		plugin.macOSCheckCommand = func(command string, args ...string) (string, error) {
			switch command {
			case "defaults":
				Expect(args).To(Equal([]string{"read", "com.apple.finder", "AppleShowAllFiles"}))
				return finder, nil
			case "DevToolsSecurity":
				Expect(args).To(Equal([]string{"-status"}))
				return "Developer mode is currently disabled", nil
			case "spctl":
				Expect(args).To(Equal([]string{"--status"}))
				return "assessments enabled", nil
			default:
				Fail("unexpected macOS check command: " + command)
				return "", errors.New("unexpected macOS check command")
			}
		}
		adapter = &recordingPrivilegeAdapter{}
		oldAdapter = sdk.DefaultPrivilegeAdapter
		oldResolver = sdk.NewPrivilegeResolver
		sdk.DefaultPrivilegeAdapter = adapter
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: "/Users/alice"}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return nil, errors.New("unexpected account lookup")
				},
				Getenv: func(string) string { return "" },
			}
		}
	})

	AfterEach(func() {
		sdk.DefaultPrivilegeAdapter = oldAdapter
		sdk.NewPrivilegeResolver = oldResolver
	})

	It("keeps preference writes and Finder restart in the user session", func() {
		Expect(plugin.applyFinderHiddenFiles(context.Background())).To(Succeed())
		Expect(adapter.plans).To(HaveLen(2))
		for _, plan := range adapter.plans {
			Expect(plan.Privilege.Scope).To(Equal(sdk.ScopeUser))
			Expect(plan.Elevate).To(BeFalse())
			Expect(plan.SwitchUser).To(BeFalse())
		}
		Expect(adapter.plans[0].Name).To(Equal("defaults"))
		Expect(adapter.plans[0].Args).To(Equal([]string{"write", "com.apple.finder", "AppleShowAllFiles", "YES"}))
		Expect(adapter.plans[1].Name).To(Equal("killall"))
		Expect(adapter.plans[1].Args).To(Equal([]string{"Finder"}))
	})

	It("applies only the selected user operation without authorization or security mutations", func() {
		plugin.goos = "darwin"
		resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true}, SystemItem{ID: "finder-hidden-files"})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).NotTo(BeEmpty())
		Expect(adapter.plans).To(HaveLen(2))
		for _, plan := range adapter.plans {
			Expect(plan.Privilege.Scope).To(Equal(sdk.ScopeUser))
			Expect(plan.Elevate).To(BeFalse())
			Expect(plan.SwitchUser).To(BeFalse())
			Expect(plan.Name).NotTo(BeElementOf("DevToolsSecurity", "spctl"))
		}
		Expect(adapter.plans[0].Name).To(Equal("defaults"))
		Expect(adapter.plans[1].Name).To(Equal("killall"))
	})

	It("restarts Finder on the next run when its restart failed", func() {
		plugin.goos = "darwin"
		configure := func() (sdk.Result, error) {
			adapter.plans = nil
			resp, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true}, SystemItem{ID: "finder-hidden-files"})
			result, _ := resp.ResultFor("finder-hidden-files")
			return result, err
		}
		killErr := errors.New("Operation not permitted")
		sdk.DefaultPrivilegeAdapter = &importCapturingAdapter{inner: adapter, killErr: &killErr}
		_, err := configure()
		Expect(err).To(MatchError(ContainSubstring("restart Finder")))

		finder, killErr = "YES", nil // the write itself worked
		result, err := configure()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
		Expect(adapter.plans).To(HaveLen(2))
		Expect(adapter.plans[1].Args).To(Equal([]string{"Finder"}))

		result, err = configure()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("requires an explicit operation instead of applying every missing setting", func() {
		plugin.goos = "darwin"
		_, err := runSystemCommand(plugin, "configure", map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring("select at least one macOS operation")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("authorizes only the selected system operation", func() {
		plugin.goos = "darwin"
		_, err := runSystemCommand(plugin, "apply", nil, SystemItem{ID: "developer-mode"})
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Name).To(Equal("DevToolsSecurity"))
		Expect(adapter.plans[0].Elevate).To(BeTrue())
	})

	It("honors dry_run on configure/apply without invoking commands", func() {
		plugin.goos = "darwin"
		req := sdktest.NewRequest("apply").
			Item(SystemItem{ID: "developer-mode"}).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(BeEmpty())
		res, ok := resp.ResultFor("developer-mode")
		Expect(ok).To(BeTrue())
		Expect(res.Status).To(Equal(sdk.StatusPlanned))
	})

	It("advertises protocol v2 metadata and describes supported commands", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("system-setup"))
		Expect(info.Roles).To(ContainElement("system"))
		Expect(info.SupportsDescribe).To(BeTrue())

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("configure").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())

		valDesc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("validate").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(valDesc.AlreadySatisfied).To(BeTrue())
	})

	It("requests system authorization only for developer mode", func() {
		Expect(plugin.applyDeveloperMode(context.Background())).To(Succeed())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Privilege.Scope).To(Equal(sdk.ScopeSystem))
		Expect(adapter.plans[0].Elevate).To(BeTrue())
		Expect(adapter.plans[0].Name).To(Equal("DevToolsSecurity"))
		Expect(adapter.plans[0].Args).To(Equal([]string{"-enable"}))
	})

	It("requests system authorization for the explicitly selected Gatekeeper operation", func() {
		Expect(plugin.applyGatekeeper(context.Background())).To(Succeed())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Privilege.Scope).To(Equal(sdk.ScopeSystem))
		Expect(adapter.plans[0].Elevate).To(BeTrue())
		Expect(adapter.plans[0].Name).To(Equal("spctl"))
		Expect(adapter.plans[0].Args).To(Equal([]string{"--master-disable"}))
	})

	It("reports native authorization denial without retrying the operation", func() {
		cause := errors.New("osascript: User canceled (-128)")
		adapter.err = sdk.NewAuthorizationDeniedError("authorization canceled", -128, cause)

		err := plugin.applyDeveloperMode(context.Background())
		var authorization *sdk.AuthorizationError
		Expect(errors.As(err, &authorization)).To(BeTrue())
		Expect(authorization.Kind).To(Equal(sdk.AuthorizationDenied))
		Expect(errors.Is(err, cause)).To(BeTrue())
		Expect(authorization.NativeExitCode).To(Equal(-128))
		Expect(sdk.ExitStatus(err)).To(Equal(1))
		Expect(err).To(MatchError(ContainSubstring("approve the macOS administrator prompt")))
		Expect(adapter.plans).To(HaveLen(1))
	})
})
