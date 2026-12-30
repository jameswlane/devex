package main

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// userCopy stands in for the plugin's second copy, which runs as the user.
type userCopy struct {
	homes   []string
	asked   int  // how often mise was asked for its npm
	deadNPM bool // mise has no Node.js left for its npm shim
}

func (u *userCopy) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		return nil // the check of the working directory
	}
	if plan.Name == "mise" {
		u.asked++
		if u.deadNPM {
			return errors.New("npm is not currently active")
		}
		return nil
	}
	u.homes = append(u.homes, plan.IntendedUser.HomeDir)
	return os.WriteFile(plan.Args[slices.Index(plan.Args, "--response")+1],
		[]byte(`{"type":"result","item":"marked","status":"installed"}`+"\n"), 0o600)
}

var _ = Describe("Under sudo (#1567)", func() {
	var (
		aliceHome string
		second    *userCopy
		recorder  *sdktest.Recorder
	)

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no sudo")
		}
		recorder = sdktest.NewRecorder(GinkgoT(), "npm")
		rootHome := GinkgoT().TempDir()
		aliceHome = GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), rootHome)
		for _, name := range []string{"MISE_SHIMS_DIR", "MISE_DATA_DIR", "XDG_DATA_HOME"} {
			GinkgoT().Setenv(name, "")
		}
		resolver, adapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = resolver, adapter })
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    true,
				CurrentUser: func() (*user.User, error) { return root, nil },
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}, nil
				},
				Getenv: os.Getenv,
			}
		}
		second = &userCopy{}
		sdk.DefaultPrivilegeAdapter = second
	})

	installed := func() {
		_, err := sdktest.RunProvider(context.Background(), NewNPMPlugin(),
			sdktest.NewRequest(sdk.CommandIsInstalled).Item(NPMItem{ItemBase: sdk.ItemBase{ID: "marked"}, Package: "marked"}).Build())
		Expect(err).NotTo(HaveOccurred())
	}
	miseNPM := func() {
		shims := filepath.Join(aliceHome, ".local", "share", "mise", "shims")
		Expect(os.MkdirAll(shims, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(shims, "npm"), nil, 0o755)).To(Succeed()) //nolint:gosec // test executable
	}

	It("uses the npm that mise manages for the user who ran sudo, as that user", func() {
		GinkgoT().Setenv("SUDO_USER", "alice")
		miseNPM()
		installed()
		Expect(second.homes).To(Equal([]string{aliceHome}))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	It("keeps using the npm on PATH when mise provides none", func() {
		GinkgoT().Setenv("SUDO_USER", "alice")
		installed()
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("keeps using the npm on PATH when mise's shim no longer works", func() {
		GinkgoT().Setenv("SUDO_USER", "alice")
		miseNPM()
		second.deadNPM = true
		installed()
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("runs nothing to plan a dry run", func() {
		GinkgoT().Setenv("SUDO_USER", "alice")
		miseNPM()
		_, err := sdktest.RunProvider(context.Background(), NewNPMPlugin(),
			sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(NPMItem{ItemBase: sdk.ItemBase{ID: "marked"}, Package: "marked"}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(second.asked).To(BeZero())
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	It("keeps plain root's npm", func() {
		GinkgoT().Setenv("SUDO_USER", "")
		miseNPM()
		installed()
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})
})
