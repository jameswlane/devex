package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/tryrun"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("devex try", func() {
	var home string
	var out bytes.Buffer
	before := func(args ...string) error {
		root := NewRootCmd("test", nil, config.CrossPlatformSettings{HomeDir: home})
		root.SetArgs(append([]string{"try"}, args...))
		root.SetOut(&out)
		root.SetErr(&out)
		return root.Execute()
	}
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		out.Reset()
		viper.Reset()
		DeferCleanup(viper.Reset)
		oldImage, oldEngine := tryImage, tryEngine
		DeferCleanup(func() { tryImage, tryEngine = oldImage, oldEngine })
		tryImage = func(platform.DetectionResult) (trybox.Choice, error) {
			return trybox.Choice{System: "Mint", Image: trybox.Image{Ref: "ubuntu:24.04", Name: "Ubuntu 24.04"}, StandIn: true}, nil
		}
		tryEngine = func(context.Context) (tryrun.Engine, error) { return nil, errors.New("engine not available") }
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Libc: "glibc"}))
	})
	DescribeTable("refuses before reading configuration or finding an engine", func(goos, system, computer string) {
		DeferCleanup(types.PinCatalogOSForTesting(goos))
		tryImage = func(platform.DetectionResult) (trybox.Choice, error) {
			Fail("image lookup")
			return trybox.Choice{}, nil
		}
		Expect(before("--config", "missing.yaml")).To(HaveOccurred())
		Expect(out.String()).To(Equal("devex try can't run on " + system + ". It uses a Linux container, which can't show how this configuration works on " + computer + ".\nNothing was installed or changed.\nTo see what would change on this computer: devex setup --dry-run\n"))
	}, Entry("macOS", "darwin", "macOS", "a Mac"), Entry("Windows", "windows", "Windows", "Windows"))
	It("shows the files and stand-in without an engine or any writes", func() {
		Expect(before("ripgrep", "--dry-run")).To(Succeed())
		Expect(out.String()).To(SatisfyAll(ContainSubstring("No local Docker or Podman"), ContainSubstring("stand-in for Mint"), ContainSubstring("ubuntu:24.04"), ContainSubstring(tryrun.Input), ContainSubstring(tryrun.Program)))
		entries, err := os.ReadDir(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
	It("refuses to install offline", func() {
		Expect(before("ripgrep", "--offline")).To(MatchError(ContainSubstring("needs the internet")))
		Expect(before("ripgrep", "--offline", "--dry-run")).To(Succeed())
		viper.Reset()
		path := filepath.Join(home, "offline.yaml")
		Expect(os.WriteFile(path, []byte("offline: true\n"), 0600)).To(Succeed())
		Expect(before("ripgrep", "--config", path)).To(MatchError(ContainSubstring("needs the internet")))
	})
	It("uses the explicit list, keeps the host Git identity out and preserves the real command", func(ctx SpecContext) {
		path := filepath.Join(home, "custom config.yaml")
		Expect(os.WriteFile(path, []byte("applications: [ripgrep]\nsetup:\n  git:\n    name: RealUser\n    email: real@example.net\n"), 0600)).To(Succeed())
		Expect(before("--config", path, "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("placeholder"))
		plan, err := tryPlan(ctx, home, nil, nil, trybox.Image{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Spec.Apps).To(HaveLen(1))
		Expect(plan.Spec.Apps[0].App.Name).To(Equal("ripgrep"))
		for _, f := range plan.Files {
			Expect(string(f.Data)).NotTo(Or(ContainSubstring("RealUser"), ContainSubstring("real@example.net")))
		}
		Expect(realCommand(nil, path)).To(ContainSubstring("devex setup --non-interactive --config '"))
		Expect(realCommand([]string{"ripgrep", "App name"}, "")).To(Equal("devex install ripgrep 'App name'"))
	})
	It("reports a missing result as unfinished without a Cobra error", func() {
		tryEngine = func(context.Context) (tryrun.Engine, error) { return &tryFixture{}, nil }
		Expect(before("ripgrep")).To(MatchError(tui.ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("0 worked, 0 failed, 1 not tried"))
		Expect(out.String()).NotTo(ContainSubstring("Error:"))
	})
	It("keeps the Ollama program and removes the service from the bundled installation", func(ctx SpecContext) {
		p, err := tryPlan(ctx, home, []string{"Ollama"}, nil, trybox.Image{})
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Spec.Steps).To(ContainElement(And(HaveField("Group", "Ollama"), HaveField("Skip", ContainSubstring("no systemd")))))
		var hooks []types.InstallCommand
		for _, a := range p.Spec.Apps {
			if a.App.Name == "Ollama" {
				hooks = a.App.SelectedOption().Hooks.PostInstall
			}
		}
		Expect(hooks).To(HaveLen(1))
		Expect(hooks[0].Shell).To(ContainSubstring("/usr/local/bin/ollama"))
		Expect(hooks[0].Shell).NotTo(ContainSubstring("systemctl"))
	})
	It("includes the default tools and shell in automated setup", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("uses Linux setup defaults")
		}
		viper.Set("setup.shell", "zsh")
		viper.Set("setup.oh_my_zsh.enabled", true)
		p, err := tryPlan(ctx, home, nil, nil, trybox.Image{})
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Spec.Steps).To(ContainElements(HaveField("Group", "ripgrep"), HaveField("Kind", tryrun.Shell), HaveField("Kind", tryrun.Zsh)))
	})
	It("does not start the hidden command on the host", func() {
		Expect(before("run-plan", tryrun.Input, "invented")).To(MatchError(ContainSubstring("only inside")))
	})
	It("refuses a real trial with no engine", func() {
		Expect(before("ripgrep")).To(MatchError("engine not available"))
	})
	It("completes names from the bundled catalog", func() {
		names, _ := completeTry(nil, nil, "ripg")
		Expect(strings.Join(names, " ")).To(ContainSubstring("ripgrep"))
	})
})

type tryFixture struct{ data bytes.Buffer }

func (f *tryFixture) Name() string                                 { return "Podman" }
func (f *tryFixture) RemoveLeftovers(context.Context) (int, error) { return 0, nil }
func (f *tryFixture) RemoveImageCommand(trybox.Image) string       { return "podman image rm base" }
func (f *tryFixture) Start(_ context.Context, opts trybox.Options) (tryrun.Box, error) {
	for _, file := range opts.Files {
		if file.Path != tryrun.Input {
			continue
		}
		var s tryrun.Spec
		Expect(json.Unmarshal(file.Data, &s)).To(Succeed())
		Expect(s.Apps).To(HaveLen(1))
		Expect(s.Apps[0].App.SelectedOption().Packages()).To(Equal([]string{"ripgrep"}))
		for _, step := range s.Steps {
			if step.Kind == tryrun.Services {
				Expect(json.NewEncoder(&f.data).Encode(tryrun.Result{ID: step.ID, Status: "checked", Detail: "service files checked"})).To(Succeed())
			}
		}
	}
	return f, nil
}
func (f *tryFixture) Run(context.Context, []string, io.Writer, io.Writer) (int, error) { return 0, nil }
func (f *tryFixture) Read(context.Context, string, int64) ([]byte, error)              { return f.data.Bytes(), nil }
func (f *tryFixture) Close() error                                                     { return nil }
func (f *tryFixture) KeptHelp() string                                                 { return "" }
