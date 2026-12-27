package commands

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Docker group check under sudo", func() {
	docker := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "docker"}}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), GinkgoT().TempDir(), "alice", 4242, 4242))
	})

	It("reads the invoking user's groups", func() {
		groups := "alice docker\n"
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.Name).To(Equal("groups"))
			Expect(plan.IntendedUser.Username).To(Equal("alice"))
			_, err := streams.Stdout.Write([]byte(groups))
			return err
		}))

		Expect(checkAppPermissions(context.Background(), docker)).To(BeEmpty())
		groups = "alice\n"
		Expect(checkAppPermissions(context.Background(), docker)).To(ContainElement(ContainSubstring("User not in docker group")))
	})

	It("adds the invoking user to the group", func() {
		bin := GinkgoT().TempDir()
		argv := filepath.Join(bin, "argv")
		Expect(os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\necho \"$@\" > '"+argv+"'\n"), 0o700)).To(Succeed()) //nolint:gosec // the fake sudo must be executable
		GinkgoT().Setenv("PATH", bin)
		GinkgoT().Setenv("USER", "root")

		attemptFixes(context.Background(), docker, &status.AppStatus{Issues: []string{"User not in docker group"}}, config.CrossPlatformSettings{})
		Expect(os.ReadFile(argv)).To(BeEquivalentTo("usermod -aG docker alice\n"))
	})
})
