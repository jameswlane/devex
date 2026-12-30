package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// userCopy runs the plugin's second copy in this process, in the user's home.
type userCopy struct{ homes []string }

func (u *userCopy) Run(ctx context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		return nil // the check of the working directory
	}
	u.homes = append(u.homes, plan.IntendedUser.HomeDir)
	req, err := sdktest.PlanRequest(plan)
	if err != nil {
		return err
	}

	rootHome, sudoUser := os.Getenv("HOME"), os.Getenv("SUDO_USER")
	defer func() { _, _ = os.Setenv("HOME", rootHome), os.Setenv("SUDO_USER", sudoUser) }()
	if err := os.Setenv("HOME", plan.IntendedUser.HomeDir); err != nil {
		return err
	}
	if err := os.Unsetenv("SUDO_USER"); err != nil {
		return err
	}
	results, runErr := NewAppimagePlugin().ExecuteRequest(ctx, req, nil)
	events := make([]sdk.Event, 0, len(results))
	for _, result := range results {
		events = append(events, sdk.Event{Type: sdk.EventResult, Item: result.Item, Status: result.Status, Changes: result.Changes, Error: result.Error})
	}
	return errors.Join(runErr, sdktest.Respond(plan, events...))
}

var _ = Describe("AppImages under sudo (#1571)", func() {
	const url = "https://example.test/tool.AppImage"
	var rootHome, aliceHome string
	var second *userCopy

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "there is no sudo")
		// The recorder sets its own home and privilege adapter, so it comes first.
		sdktest.NewRecorder(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		second = &userCopy{}
		rootHome, aliceHome = sdktest.UnderSudo(GinkgoT(), second)
		transport := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = transport })
		http.DefaultTransport = &recordingTransport{status: http.StatusOK}
	})

	readFile := func(path string) string {
		GinkgoHelper()
		content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	run := func(scope, command string) sdk.ResultStatus {
		GinkgoHelper()
		item := AppimageItem{PackagesItem: sdk.PackagesItem{ID: "Tool"}, URL: url, InstalledBinary: "tool"}
		resp, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(),
			sdktest.NewRequest(command).Scope(scope).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("Tool"))
		return resp.Results[0].Status
	}

	It("keeps the AppImage and its menu entry in the home of the user who ran sudo", func() {
		binary := filepath.Join(aliceHome, "Applications", "tool")
		entry := filepath.Join(aliceHome, ".local", "share", "applications", "tool.desktop")

		Expect(run("", sdk.CommandInstall)).To(Equal(sdk.StatusInstalled))
		Expect(binary).To(BeAnExistingFile())
		Expect(readFile(entry)).To(ContainSubstring("\nExec=" + binary + "\n"))
		Expect(run("", sdk.CommandInstall)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(run("", sdk.CommandIsInstalled)).To(Equal(sdk.StatusInstalled))

		Expect(os.WriteFile(binary, []byte("an older release"), 0o600)).To(Succeed()) // an existing file keeps its mode
		Expect(run("", sdk.CommandUpgrade)).To(Equal(sdk.StatusUpgraded))
		Expect(readFile(binary)).To(Equal("AppImage fixture"))

		Expect(run("", sdk.CommandUninstall)).To(Equal(sdk.StatusRemoved))
		Expect(binary).NotTo(BeAnExistingFile())
		Expect(entry).NotTo(BeAnExistingFile())
		Expect(run("", sdk.CommandUninstall)).To(Equal(sdk.StatusNotInstalled))

		Expect(second.homes).To(HaveLen(6))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})

	It("does not follow the user's XDG_DATA_HOME at system scope", func() {
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(aliceHome, "data"))
		Expect(run("system", sdk.CommandInstall)).To(Equal(sdk.StatusInstalled))
		Expect(filepath.Join(rootHome, ".local", "share", "applications", "tool.desktop")).To(BeAnExistingFile())
		Expect(os.ReadDir(aliceHome)).To(BeEmpty())
	})

	DescribeTable("keeps root's own home", func(sudoUser, scope string) {
		GinkgoT().Setenv("SUDO_USER", sudoUser)
		Expect(run(scope, sdk.CommandInstall)).To(Equal(sdk.StatusInstalled))
		Expect(filepath.Join(rootHome, "Applications", "tool")).To(BeAnExistingFile())
		Expect(second.homes).To(BeEmpty())
		Expect(os.ReadDir(aliceHome)).To(BeEmpty())
	},
		Entry("as plain root", "", ""),
		Entry("at system scope", "alice", "system"),
	)
})
