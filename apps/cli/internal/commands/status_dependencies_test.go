package commands

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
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
		statuses := checkDependencies(context.Background(), []string{"Helper"}, nil, settings)
		Expect(statuses).To(HaveLen(1))
		Expect(statuses[0].Status).To(Equal("error"))
		Expect(statuses[0].Error).NotTo(BeEmpty())
	})

	It("reports a provider without an installed query as unknown", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"apt": {}}))
		Expect(checkDependencies(context.Background(), []string{"Helper"}, nil, settings)).To(Equal([]status.DependencyStatus{{Name: "Helper", Status: "unknown"}}))
	})

	It("looks for a name that is no application on PATH", func() {
		Expect(checkDependencies(context.Background(), []string{"no-such-command"}, nil, settings)).To(Equal([]status.DependencyStatus{{Name: "no-such-command", Status: "not_installed"}}))
	})
})

var _ = Describe("Service status", func() {
	const (
		running    = "Id=%s\nLoadState=loaded\nActiveState=active\n"
		stopped    = "Id=%s\nLoadState=loaded\nActiveState=inactive\n"
		masked     = "Id=%s\nLoadState=masked\nActiveState=inactive\n"
		missing    = "Id=%s\nLoadState=not-found\nActiveState=inactive\n"
		notRunning = "Service not running: "
	)
	var bin string

	script := func(name, body string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o700)).To(Succeed()) //nolint:gosec // the fake command must be executable
	}

	BeforeEach(func() {
		if runtime.GOOS != "linux" {
			Skip("services are only checked through systemd")
		}
		bin = GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", bin)
	})

	// host gives the machine a systemctl that knows only units, a map of unit
	// name to what `systemctl show` prints for it.
	host := func(units map[string]string) {
		GinkgoHelper()
		cases := ""
		for name, output := range units {
			cases += fmt.Sprintf("%s) printf '%s' ;;\n", name, output)
		}
		script("systemctl", "for unit; do :; done\ncase \"$unit\" in\n"+cases+"*) printf '"+missing+"' \"$unit\" ;;\nesac\n")
	}
	unit := func(state, id string) string { return fmt.Sprintf(state, id) }

	diagnose := func(app *types.AppConfig) status.AppStatus {
		GinkgoHelper()
		result := status.AppStatus{Name: app.Name, Installed: true}
		diagnoseInstalledApp(context.Background(), app, nil, config.CrossPlatformSettings{}, false, &result)
		return result
	}
	native := func(name string) *types.AppConfig {
		return &types.AppConfig{BaseConfig: types.BaseConfig{Name: name}, InstallMethod: "apt"}
	}
	fix := func(app *types.AppConfig, result status.AppStatus) string {
		GinkgoHelper()
		log := filepath.Join(GinkgoT().TempDir(), "sudo.log")
		script("sudo", "echo \"$*\" >> '"+log+"'\n")
		attemptFixes(context.Background(), &bytes.Buffer{}, app, &result)
		calls, err := os.ReadFile(log) //nolint:gosec // written by the fake sudo
		if err != nil {
			Expect(err).To(MatchError(os.ErrNotExist))
		}
		return string(calls)
	}

	DescribeTable("checks only the units the host has (#1462)", func(app string, units map[string]string, services []string, issues []string, started string) {
		host(units)
		result := diagnose(native(app))
		Expect(result.Services).To(HaveLen(len(services)))
		for i, name := range services {
			Expect(result.Services[i].Name).To(Equal(name))
		}
		var found []string
		for _, issue := range result.Issues {
			if strings.HasPrefix(issue, notRunning) || strings.HasPrefix(issue, failedServiceIssue) {
				found = append(found, issue)
			}
		}
		Expect(found).To(Equal(issues))
		Expect(fix(native(app), result)).To(Equal(started))
	},
		Entry("Redis on Debian, running", "redis", map[string]string{"redis-server.service": unit(running, "redis-server.service")},
			[]string{"redis-server.service"}, nil, ""),
		Entry("Redis on Fedora, running", "redis", map[string]string{"redis.service": unit(running, "redis.service")},
			[]string{"redis.service"}, nil, ""),
		Entry("MySQL on Fedora, running", "mysql", map[string]string{"mysqld.service": unit(running, "mysqld.service")},
			[]string{"mysqld.service"}, nil, ""),
		Entry("one of two alternatives running", "mysql", map[string]string{"mysql.service": unit(stopped, "mysql.service"), "mysqld.service": unit(running, "mysqld.service")},
			[]string{"mysql.service", "mysqld.service"}, nil, ""),
		Entry("an existing unit stopped", "redis", map[string]string{"redis-server.service": unit(stopped, "redis-server.service")},
			[]string{"redis-server.service"}, []string{notRunning + "redis-server.service"}, "systemctl start redis-server.service\n"),
		Entry("two names for one stopped unit", "redis", map[string]string{"redis.service": unit(stopped, "redis-server.service"), "redis-server.service": unit(stopped, "redis-server.service")},
			[]string{"redis-server.service"}, []string{notRunning + "redis-server.service"}, "systemctl start redis-server.service\n"),
		Entry("two alternatives stopped, of which --fix starts one", "mysql", map[string]string{"mysql.service": unit(stopped, "mysql.service"), "mysqld.service": unit(stopped, "mysqld.service")},
			[]string{"mysql.service", "mysqld.service"}, []string{notRunning + "mysql.service", notRunning + "mysqld.service"}, "systemctl start mysql.service\n"),
		Entry("a unit left masked by a removed package", "redis", map[string]string{"redis-server.service": unit(masked, "redis-server.service")},
			nil, nil, ""),
		Entry("no unit", "redis", nil, nil, nil, ""),
	)

	It("has no units to check on a host without systemd", func() {
		result := diagnose(native("redis"))
		Expect(result.Services).To(BeEmpty())
		Expect(result.Issues).NotTo(ContainElement(HavePrefix(failedServiceIssue)))
	})

	It("counts only the units the host has as an uninstall risk", func() {
		host(map[string]string{"redis-server.service": unit(running, "redis-server.service")})
		Expect(diagnose(native("redis")).UninstallInfo.UninstallRisks).To(Equal([]string{"Will stop 1 system service(s)"}))
	})

	It("reports a check that could not reach systemd as failed and leaves the service alone", func() {
		script("systemctl", "exit 1\n")
		result := diagnose(native("redis"))
		Expect(result.Services).To(HaveEach(HaveField("Status", "error")))
		Expect(result.Issues).To(ContainElement("Failed to check service: redis.service"))
		Expect(result.Issues).NotTo(ContainElement(ContainSubstring("not running")))
		Expect(containsCriticalIssue(result.Issues)).To(BeTrue())
		Expect(fix(native("redis"), result)).To(BeEmpty())
	})

	It("says once that it can't read the journal, and does not call that an error", func() {
		host(map[string]string{"nginx.service": unit(running, "nginx.service"), "redis.service": unit(running, "redis.service")})
		script("journalctl", "echo 'No journal files were opened due to insufficient permissions.' >&2; exit 1\n")
		issues := diagnose(native("redis")).Issues
		Expect(slices.DeleteFunc(issues, func(issue string) bool { return !strings.HasPrefix(issue, "Failed to check service logs: ") })).To(HaveLen(1))
	})

	It("does not read a finding into another tool's reason", func() {
		Expect(containsCriticalIssue([]string{"repository-status failed: snap info tool: snapd is not running"})).To(BeFalse())
		Expect(containsCriticalIssue([]string{"Failed to check dependency git: no answer"})).To(BeTrue())
	})

	Context("with the app in a Docker container", func() {
		inDocker := func(name string) *types.AppConfig {
			app := (&types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "docker", Config: map[string]any{
				"packages": []any{"image:1"},
				"options":  map[string]any{"flags": []any{"-d", "--name=devex-db"}},
			}}}}).ToLegacyAppConfig()
			return &app
		}
		container := func(state string) {
			script("docker", `[ "$*" = "container inspect --format {{.State.Status}} -- devex-db" ] && echo `+state+"\n")
		}

		BeforeEach(func() {
			// The host's own, unrelated installation is stopped.
			host(map[string]string{
				"redis-server.service": unit(stopped, "redis-server.service"),
				"mysql.service":        unit(stopped, "mysql.service"),
			})
		})

		DescribeTable("finds nothing wrong with a running one (#1462)", func(name string) {
			container("running")
			result := diagnose(inDocker(name))
			Expect(result.Issues).To(BeEmpty())
			Expect(result.Services).To(BeEmpty())
			Expect(result.HealthCheckResult).To(Equal("healthy"))
			Expect(result.UninstallInfo.UninstallRisks).To(BeEmpty())
		},
			Entry(nil, "Redis"), Entry(nil, "MySQL"), Entry(nil, "PostgreSQL"), Entry(nil, "MongoDB"),
		)

		It("still reports a stopped one as an error, and does not start a host unit for it", func() {
			container("exited")
			result := diagnose(inDocker("Redis"))
			Expect(result.Issues).To(Equal([]string{"Health check failed: container devex-db is not running (exited)"}))
			Expect(containsCriticalIssue(result.Issues)).To(BeTrue())
			Expect(fix(inDocker("Redis"), result)).To(BeEmpty())
		})
	})

	DescribeTable("says only what Docker Desktop waits for", func(system string, state dockerdesktop.Status, want, issue string) {
		DeferCleanup(types.PinCatalogOSForTesting(system))
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		old := desktopState
		DeferCleanup(func() { desktopState = old })
		desktopState = func(context.Context) dockerdesktop.Status { return state }
		result := status.AppStatus{Installed: true, Status: "healthy"}
		statusDiagnostics(nil, false)(context.Background(), config.CrossPlatformSettings{}, types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: types.InstallMethodVendor}, &result)
		Expect(strings.Join(result.Issues, "\n")).To(Equal(issue))
		Expect(result.Status).To(Equal(want))
		Expect(result.RestartRequired).To(Equal(state == dockerdesktop.NeedsRestart))
		Expect(result.Services).To(BeEmpty())
	},
		Entry("a restart", "windows", dockerdesktop.NeedsRestart, "warning", "Restart Windows, then open Docker Desktop."),
		Entry("its first start", "darwin", dockerdesktop.FirstStart, "warning", "Open Docker Desktop and accept its terms if asked."),
		Entry("nothing", "windows", dockerdesktop.Ready, "healthy", ""))
	It("still checks the files of a Docker that DevEx only configures", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		old := desktopState
		DeferCleanup(func() { desktopState = old })
		desktopState = func(context.Context) dockerdesktop.Status { Fail("asked about Docker Desktop"); return "" }
		result := status.AppStatus{Installed: true, Status: "healthy"}
		statusDiagnostics(mocks.NewMockRepository(), false)(context.Background(), config.CrossPlatformSettings{}, types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: types.InstallMethodConfig}, &result)
	})
})
