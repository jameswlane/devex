package installers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("DockerReady (#777)", func() {
	It("describes package-manager-docker@0.1.9 ensure-installed --add-user and reports satisfied", func() {
		describer := &fakeSystemAccessDescriber{
			desc: sdk.Description{
				SchemaVersion:    sdk.DescriptionSchemaVersion,
				Plugin:           "package-manager-docker",
				Command:          sdk.CommandEnsureInstalled,
				AlreadySatisfied: true,
			},
		}

		satisfied, known := dockerReady(context.Background(), describer, true)
		Expect(known).To(BeTrue())
		Expect(satisfied).To(BeTrue())
		Expect(describer.ensureCalls).To(Equal(1))
		Expect(describer.ensuredPlugin).To(Equal("package-manager-docker"))
		Expect(describer.ensuredMinVer).To(Equal("0.1.9"))
		Expect(describer.describeCalls).To(Equal(1))
		Expect(describer.describedPlugin).To(Equal("package-manager-docker"))
		Expect(describer.describedReq.Command).To(Equal(sdk.CommandEnsureInstalled))
		var settings map[string]any
		Expect(json.Unmarshal(describer.describedReq.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{"add_user": true}))
	})

	It("reports known=true, satisfied=false when the daemon is not ready", func() {
		describer := &fakeSystemAccessDescriber{
			desc: sdk.Description{
				SchemaVersion:    sdk.DescriptionSchemaVersion,
				Plugin:           "package-manager-docker",
				Command:          sdk.CommandEnsureInstalled,
				AlreadySatisfied: false,
			},
		}

		satisfied, known := dockerReady(context.Background(), describer, true)
		Expect(known).To(BeTrue())
		Expect(satisfied).To(BeFalse())
	})

	It("never installs or updates plugins when allowEnsure is false (dry run / planning)", func() {
		describer := &fakeSystemAccessDescriber{
			desc: sdk.Description{
				SchemaVersion:    sdk.DescriptionSchemaVersion,
				Plugin:           "package-manager-docker",
				Command:          sdk.CommandEnsureInstalled,
				AlreadySatisfied: true,
			},
		}

		satisfied, known := dockerReady(context.Background(), describer, false)
		Expect(known).To(BeTrue())
		Expect(satisfied).To(BeTrue())
		Expect(describer.ensureCalls).To(Equal(0))
		Expect(describer.describeCalls).To(Equal(1))
	})

	It("counts a docker info that succeeds as ready when plugins aren't loaded, and anything else as unknown", func() {
		if runtime.GOOS == "windows" {
			Skip("uses a shell script as docker")
		}
		DeferCleanup(SetPluginBootstrapForTesting(nil))
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		bin := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", bin)
		script := func(exit string) {
			Expect(os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit "+exit+"\n"), 0o755)).To(Succeed()) //nolint:gosec // test executable
		}

		script("0")
		satisfied, known := DockerReady(context.Background())
		Expect([]bool{satisfied, known}).To(Equal([]bool{true, true}))

		script("1")
		satisfied, known = DockerReady(context.Background())
		Expect([]bool{satisfied, known}).To(Equal([]bool{false, false}))
	})

	It("reports unknown when bootstrap is nil, ensure fails, or describe fails", func() {
		DeferCleanup(SetPluginBootstrapForTesting(nil))
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		satisfied, known := DockerReady(context.Background())
		Expect(known).To(BeFalse())
		Expect(satisfied).To(BeFalse())

		ensureFails := &fakeSystemAccessDescriber{ensureErr: errors.New("offline")}
		satisfied, known = dockerReady(context.Background(), ensureFails, true)
		Expect(known).To(BeFalse())
		Expect(satisfied).To(BeFalse())
		Expect(ensureFails.describeCalls).To(Equal(0))

		describeFails := &fakeSystemAccessDescriber{describeErr: sdk.ErrDescribeUnsupported}
		satisfied, known = dockerReady(context.Background(), describeFails, true)
		Expect(known).To(BeFalse())
		Expect(satisfied).To(BeFalse())
	})

	It("applies only to Linux options whose InstalledBinary is docker", func() {
		opt := types.InstallOption{Verify: types.Verify{Binary: "docker"}}

		restoreLinux := types.PinCatalogOSForTesting("linux")
		Expect(IsLinuxDockerOption(opt)).To(BeTrue())
		Expect(IsLinuxDockerOption(types.InstallOption{Verify: types.Verify{Binary: "git"}})).To(BeFalse())
		restoreLinux()

		restoreMac := types.PinCatalogOSForTesting("darwin")
		Expect(IsLinuxDockerOption(opt)).To(BeFalse())
		restoreMac()

		restoreWin := types.PinCatalogOSForTesting("windows")
		Expect(IsLinuxDockerOption(opt)).To(BeFalse())
		restoreWin()
	})
})
