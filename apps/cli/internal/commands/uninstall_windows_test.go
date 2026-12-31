//go:build windows

package commands

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Uninstall systemd guards on Windows", func() {
	DescribeTable("never runs systemctl or sudo even when both are on PATH",
		func(elevated, asRoot bool) {
			recorder := sdktest.NewRecorder(GinkgoT(), "systemctl")
			recorder.Fallback("systemctl", sdktest.Response{
				Stdout: "Id=docker.service\nLoadState=loaded\nActiveState=active\nExecStart={ path=/usr/bin/dockerd ; }\n",
			})

			origResolver := sdk.NewPrivilegeResolver
			DeferCleanup(func() { sdk.NewPrivilegeResolver = origResolver })
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				r := origResolver()
				r.Elevated = elevated
				return r
			}

			origRoot := runningAsRoot
			DeferCleanup(func() { runningAsRoot = origRoot })
			runningAsRoot = func() bool { return asRoot }

			ctx := context.Background()
			app := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "docker"}}

			units, err := appUnits(ctx, app)
			Expect(err).NotTo(HaveOccurred())
			Expect(units).To(BeEmpty())

			exists, err := unitFileExists(ctx, "docker.service")
			Expect(err).NotTo(HaveOccurred())
			Expect(exists).To(BeFalse())

			Expect(changeUnits(ctx, []string{"docker.service"}, "stop", "disable")).To(Succeed())
			Expect(systemctlAppUnits(ctx, app, "stop", "disable")).To(Succeed())
			Expect(stopAppServices(ctx, app)).To(Succeed())
			Expect(restartAppServices(ctx, app)).To(Succeed())

			stopped, err := stopActiveUnits(ctx, app)
			Expect(err).NotTo(HaveOccurred())
			Expect(stopped).To(BeEmpty())
			Expect(startUnits(ctx, "docker", []string{"docker.service"})).To(BeEmpty())

			Expect(remainingDockerEngine(ctx)).NotTo(ContainSubstring("docker.service"))
			Expect(remainingContainerd(ctx)).To(BeEmpty())

			Expect(recorder.Calls("systemctl")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("regular shell", false, false),
		Entry("elevated shell", true, false),
		Entry("elevated shell with root flag", true, true),
	)
})
