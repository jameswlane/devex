package commands

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Dependency status", func() {
	settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{{
		Name:    "Helper",
		Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"helper"}}}},
	}}}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	It("reports an unavailable plugin as an error, not as a missing dependency", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{}))
		statuses := checkDependencies(context.Background(), []string{"Helper"}, settings)
		Expect(statuses).To(HaveLen(1))
		Expect(statuses[0].Status).To(Equal("error"))
		Expect(statuses[0].Error).NotTo(BeEmpty())
	})

	It("reports a provider without an installed query as unknown", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"apt": {}}))
		Expect(checkDependencies(context.Background(), []string{"Helper"}, settings)).To(Equal([]status.DependencyStatus{{Name: "Helper", Status: "unknown"}}))
	})

	It("looks for a name that is no application on PATH", func() {
		Expect(checkDependencies(context.Background(), []string{"no-such-command"}, settings)).To(Equal([]status.DependencyStatus{{Name: "no-such-command", Status: "not_installed"}}))
	})
})

var _ = Describe("Service status", func() {
	redis := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "redis"}}

	// diagnose runs the service checks with a systemctl whose output and exit
	// code the caller picks.
	diagnose := func(state string, code int) status.AppStatus {
		GinkgoHelper()
		if runtime.GOOS != "linux" {
			Skip("services are only checked through systemd")
		}
		bin := GinkgoT().TempDir()
		script := fmt.Sprintf("#!/bin/sh\nprintf '%s'\nexit %d\n", state, code)
		Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o700)).To(Succeed()) //nolint:gosec // the fake systemctl must be executable
		GinkgoT().Setenv("PATH", bin)
		result := status.AppStatus{Name: "redis", Installed: true}
		diagnoseInstalledApp(context.Background(), redis, config.CrossPlatformSettings{}, false, &result)
		return result
	}

	It("reports a stopped service as not running", func() {
		result := diagnose("inactive\n", 3)
		Expect(result.Services).To(HaveEach(HaveField("Status", "inactive")))
		Expect(result.Issues).To(ContainElement("Service not running: redis.service"))
	})

	It("reports a check that could not reach systemd as failed and leaves the service alone", func() {
		result := diagnose("", 1)
		Expect(result.Services).To(HaveEach(HaveField("Status", "error")))
		Expect(result.Issues).To(ContainElement("Failed to check service: redis.service"))
		Expect(result.Issues).NotTo(ContainElement(ContainSubstring("not running")))
		Expect(containsCriticalIssue(result.Issues)).To(BeTrue())

		var progress bytes.Buffer
		attemptFixes(context.Background(), &progress, redis, &result)
		Expect(progress.String()).NotTo(ContainSubstring("start service"))
	})
})
