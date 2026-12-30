package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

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
	return sdktest.Respond(plan, sdk.Event{Type: sdk.EventResult, Item: "marked", Status: sdk.StatusInstalled})
}

var _ = Describe("Under sudo (#1567)", func() {
	var (
		aliceHome string
		second    *userCopy
		recorder  *sdktest.Recorder
	)

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "there is no sudo")
		recorder = sdktest.NewRecorder(GinkgoT(), "npm")
		for _, name := range []string{"MISE_SHIMS_DIR", "MISE_DATA_DIR"} {
			GinkgoT().Setenv(name, "")
		}
		second = &userCopy{}
		_, aliceHome = sdktest.UnderSudo(GinkgoT(), second)
	})

	installed := func() {
		_, err := sdktest.RunProvider(context.Background(), NewNPMPlugin(),
			sdktest.NewRequest(sdk.CommandIsInstalled).Item(NPMItem{ItemBase: sdk.ItemBase{ID: "marked"}, Package: "marked"}).Build())
		Expect(err).NotTo(HaveOccurred())
	}
	miseNPM := func() {
		shims := filepath.Join(aliceHome, ".local", "share", "mise", "shims")
		Expect(os.MkdirAll(shims, 0o750)).To(Succeed())
		program, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		testhost.Symlink(GinkgoT(), program, filepath.Join(shims, "npm")) // mise's shims are links too
	}

	It("uses the npm that mise manages for the user who ran sudo, as that user", func() {
		miseNPM()
		installed()
		Expect(second.homes).To(Equal([]string{aliceHome}))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	It("keeps using the npm on PATH when mise provides none", func() {
		installed()
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("keeps using the npm on PATH when mise's shim no longer works", func() {
		miseNPM()
		second.deadNPM = true
		installed()
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("runs nothing to plan a dry run", func() {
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
