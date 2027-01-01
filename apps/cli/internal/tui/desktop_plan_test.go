package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Docker Desktop installation plan", func() {
	var state dockerdesktop.Status
	var probes, waits int
	app := func(name, provider string, deps ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, DependencyApps: deps, Install: []types.InstallOption{{Provider: provider, Config: map[string]any{"packages": []string{name}}}}}
	}
	db := app("Database", "docker")
	client := app("Client", "brew", db.Name)
	tools := app("Tools", "brew", client.Name)
	editor := app("Editor", "brew")
	desktop := app("Docker", "brew")
	desktop.Install[0].SystemRequirements.DockerDesktop = true
	apps := []types.CrossPlatformApp{tools, client, db, editor}
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		origState, origWait := desktopState, waitForDesktop
		DeferCleanup(func() { desktopState, waitForDesktop = origState, origWait })
		state, probes, waits = dockerdesktop.Starting, 0, 0
		desktopState = func(context.Context) dockerdesktop.Status { probes++; return state }
		waitForDesktop = func(context.Context, dockerdesktop.Status) dockerdesktop.Status { waits++; return dockerdesktop.Ready }
		viper.Reset()
		DeferCleanup(viper.Reset)
	})
	plan := func(items []types.CrossPlatformApp, preview bool) TerminalPlan {
		return PlanTerminalInstalls(context.Background(), items, nil, nil, preview)
	}
	It("previews without waiting or changing the requested apps", func() {
		p := plan(apps, true)
		Expect(probes).To(Equal(1))
		Expect(waits).To(BeZero())
		Expect(p.Ready).To(Equal([]types.CrossPlatformApp{editor}))
		Expect(p.Waiting).To(Equal([]string{db.Name, client.Name, tools.Name}))
		Expect(p.DeferredApps()).To(HaveLen(3))
		Expect(apps[0].Name).To(Equal(tools.Name))
		var out bytes.Buffer
		Expect(p.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("devex install -- Database Client Tools"))
		Expect(out.String()).To(ContainSubstring(string(state)))
		Expect(out.String()).NotTo(ContainSubstring("another terminal"))
	})
	It("waits only for an engine that is starting", func() {
		Expect(plan(apps, false).Ready).To(Equal(apps))
		state = dockerdesktop.Ready
		Expect(plan(apps, false).Ready).To(Equal(apps))
		Expect(waits).To(Equal(1))
	})
	It("never probes on Linux or for unrelated installs", func() {
		Expect(plan([]types.CrossPlatformApp{editor}, false).Waiting).To(BeEmpty())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		Expect(plan(apps, false).Ready).To(Equal(apps))
		Expect(probes).To(BeZero())
	})
	It("keeps containers pending after installer failure and never reports Docker installed", func() {
		state = dockerdesktop.NotInstalled
		p := plan([]types.CrossPlatformApp{desktop, db}, false)
		failure := errors.New("installer failed")
		var out bytes.Buffer
		Expect(p.Report(&out, failure)).To(MatchError(failure))
		Expect(out.String()).To(ContainSubstring("devex install -- Database"))
		Expect(out.String()).NotTo(ContainSubstring("is installed"))
		Expect(out.String()).To(ContainSubstring("Waiting for Docker: Database. " + string(dockerdesktop.NotInstalled)))
		Expect(waits).To(BeZero())
	})
	It("still reports a successful Desktop installation if a different app fails", func() {
		state = dockerdesktop.FirstStart
		p := plan([]types.CrossPlatformApp{desktop, editor}, false)
		p.RecordInstalled(desktop.Name)
		failure := errors.New("editor failed")
		var out bytes.Buffer
		Expect(p.Report(&out, failure)).To(MatchError(failure))
		Expect(out.String()).To(ContainSubstring("installed but not ready. " + string(state)))
	})
	It("drops the next steps of a Desktop that this computer can't run yet", func() {
		state = dockerdesktop.NotInstalled
		p := plan([]types.CrossPlatformApp{desktop, db}, true)
		p.RefuseDesktop()
		var out bytes.Buffer
		Expect(p.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).NotTo(ContainSubstring("After installing"))
		Expect(out.String()).To(ContainSubstring("Waiting for Docker: Database. " + string(dockerdesktop.NotInstalled)))
	})
	It("leaves a denied socket to sudo on macOS only", func() {
		state = dockerdesktop.Denied
		Expect(plan(apps, false).Ready).To(Equal(apps))
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		Expect(plan(apps, false).Waiting).To(HaveLen(3))
	})
	It("refuses a rollback batch whose containers would fail", func() {
		state = dockerdesktop.NeedsStart
		Expect(CheckRollbackDocker(context.Background(), apps, false)).To(MatchError("cannot install the rollback batch until Docker is ready: Database, Client, Tools. Start Docker Desktop."))
		Expect(CheckRollbackDocker(context.Background(), []types.CrossPlatformApp{desktop, editor}, false)).To(Succeed())
		state = dockerdesktop.Ready
		Expect(CheckRollbackDocker(context.Background(), apps, false)).To(Succeed())
	})
	It("reports nothing when the check after the install is canceled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		desktopState = func(context.Context) dockerdesktop.Status { cancel(); return dockerdesktop.FirstStart }
		p := RollbackPlan(ctx, []types.CrossPlatformApp{desktop}, false)
		var out bytes.Buffer
		Expect(p.Report(&out, nil)).To(Succeed())
		Expect(out.String()).To(BeEmpty())
	})
	DescribeTable("says what is left of a Desktop that a failed rollback batch leaves behind", func(left bool) {
		dir := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", dir)
		GinkgoT().Setenv("HOME", dir)
		fresh := desktop
		fresh.Verify.Binary = "docker"
		state = dockerdesktop.FirstStart
		p := RollbackPlan(context.Background(), []types.CrossPlatformApp{fresh, editor}, false)
		if left {
			sdktest.NewRecorder(GinkgoT(), "docker")
		}
		failure := errors.New("editor failed")
		var out bytes.Buffer
		Expect(p.Report(&out, failure)).To(MatchError(failure))
		if left {
			Expect(out.String()).To(ContainSubstring(string(state)))
		} else {
			Expect(out.String()).To(BeEmpty())
		}
	}, Entry("still installed", true), Entry("removed", false))
	It("rechecks the engine after installation", func() {
		state = dockerdesktop.NotInstalled
		p := plan([]types.CrossPlatformApp{desktop, db}, false)
		state = dockerdesktop.NeedsRestart
		var out bytes.Buffer
		Expect(p.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("installed but not ready. Restart Windows"))
	})
	It("finds an existing per-user installation off PATH and leaves installation complete", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		root := GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", root)
		GinkgoT().Setenv("ProgramFiles", root)
		GinkgoT().Setenv("PATH", root)
		file := filepath.Join(root, "Programs", "DockerDesktop", "resources", "bin", "docker.exe")
		Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		existing := desktop
		existing.Verify.Binary = "docker"
		Expect(BinaryPresent(existing.SelectedOption())).To(BeTrue())
		state = dockerdesktop.NewTerminal
		var p TerminalPlan
		p.TrackDocker(context.Background(), []types.CrossPlatformApp{existing})
		var out bytes.Buffer
		Expect(p.Report(&out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(string(state)))
	})
})
