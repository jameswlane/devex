package templateexec_test

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type orderingHookRecorder struct {
	events []string
	onRun  func(script string)
}

func (r *orderingHookRecorder) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	script := plan.Args[len(plan.Args)-1]
	if r.onRun != nil {
		r.onRun(script)
	}
	r.events = append(r.events, script)
	return nil
}

func (r *orderingHookRecorder) RunPlugin(_ context.Context, _ string, _ sdk.Request, _ templateexec.PluginExecOptions) (sdk.Response, error) {
	r.events = append(r.events, "install")
	return sdk.Response{}, nil
}

var _ = Describe("Template app step hook actions (#1171)", func() {
	var (
		home     string
		recorder *orderingHookRecorder
	)

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = origResolver, origAdapter
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		recorder = &orderingHookRecorder{}
		sdk.DefaultPrivilegeAdapter = recorder
	})

	It("applies copy, shell_init/path, and shell hooks in order for a template app step", func() {
		src := filepath.Join(home, "hook-src.txt")
		dst := filepath.Join(home, "hook-dst.txt")
		Expect(os.WriteFile(src, []byte("copied-before-shell"), 0o600)).To(Succeed())

		var observedCopy, observedRC string
		recorder.onRun = func(script string) {
			if script == "after-copy-and-rc" {
				if data, err := os.ReadFile(dst); err == nil {
					observedCopy = string(data)
				}
				if data, err := os.ReadFile(filepath.Join(home, ".bashrc")); err == nil {
					observedRC = string(data)
				}
			}
		}

		step := templates.PlannedStep{
			ID:      "demo",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"demo"}},
			App: &types.AppConfig{
				BaseConfig: types.BaseConfig{Name: "demo"},
				PreInstall: []types.InstallCommand{
					{Copy: &types.CopyCommand{Source: "$HOME/hook-src.txt", Destination: "$HOME/hook-dst.txt"}},
					{ShellInit: map[string]string{"bash": `eval "$(demo init bash)"`}, Path: []string{"/opt/demo/bin"}},
					{Shell: "after-copy-and-rc"},
				},
			},
		}

		ctx := shellrc.WithShell(context.Background(), "bash")
		_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(ctx, step)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.events).To(Equal([]string{"after-copy-and-rc", "install"}))
		Expect(observedCopy).To(Equal("copied-before-shell"))
		Expect(observedRC).To(ContainSubstring(`eval "$(demo init bash)"`))
		Expect(observedRC).To(ContainSubstring("/opt/demo/bin"))
	})

	It("runs the hooks of an app that installs through its own plugin command", func() {
		_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(context.Background(), templates.PlannedStep{
			ID:      "docker",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-docker", Command: "ensure-installed"},
			App: &types.AppConfig{
				BaseConfig:     types.BaseConfig{Name: "docker"},
				InstallMethod:  types.InstallMethodPlugin,
				InstallCommand: "package-manager-docker ensure-installed",
				PreInstall:     []types.InstallCommand{{Shell: "before"}},
				PostInstall:    []types.InstallCommand{{Shell: "after"}},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.events).To(Equal([]string{"before", "install", "after"}))
	})

	It("interrupts a sleep hook in a template app step when the context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		step := templates.PlannedStep{
			ID:      "sleep-demo",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"demo"}},
			App: &types.AppConfig{
				BaseConfig: types.BaseConfig{Name: "sleep-demo"},
				PreInstall: []types.InstallCommand{
					{Sleep: 5},
					{Shell: "after-cancel"},
				},
			},
		}

		start := time.Now()
		_, err := (templateexec.PluginStepExecutor{PluginExecutor: recorder}).ExecuteStep(ctx, step)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "expected context.Canceled, got: %v", err)
		Expect(time.Since(start)).To(BeNumerically("<", 2*time.Second))
		Expect(recorder.events).To(BeEmpty())
	})
})
