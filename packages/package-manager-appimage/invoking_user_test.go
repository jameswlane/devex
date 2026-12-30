package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"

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
	data, err := os.ReadFile(plan.Args[slices.Index(plan.Args, "--request")+1])
	if err != nil {
		return err
	}
	var req sdk.Request
	if err := json.Unmarshal(data, &req); err != nil {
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
	var out []byte
	for _, result := range results {
		line, err := json.Marshal(sdk.Event{Type: sdk.EventResult, Item: result.Item, Status: result.Status, Changes: result.Changes, Error: result.Error})
		if err != nil {
			return err
		}
		out = append(append(out, line...), '\n')
	}
	if err := os.WriteFile(plan.Args[slices.Index(plan.Args, "--response")+1], out, 0o600); err != nil {
		return err
	}
	return runErr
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
		rootHome, aliceHome = GinkgoT().TempDir(), GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), rootHome)
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		GinkgoT().Setenv("SUDO_USER", "alice")
		resolver, adapter, transport := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter, http.DefaultTransport
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter, http.DefaultTransport = resolver, adapter, transport
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: true,
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}, nil
				},
				Getenv: os.Getenv,
			}
		}
		second = &userCopy{}
		sdk.DefaultPrivilegeAdapter = second
		http.DefaultTransport = &recordingTransport{status: http.StatusOK}
	})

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
		Expect(os.ReadFile(entry)).To(ContainSubstring("\nExec=" + binary + "\n"))
		Expect(run("", sdk.CommandInstall)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(run("", sdk.CommandIsInstalled)).To(Equal(sdk.StatusInstalled))

		Expect(os.WriteFile(binary, []byte("an older release"), 0o755)).To(Succeed()) // #nosec G306 -- an AppImage is executable
		Expect(run("", sdk.CommandUpgrade)).To(Equal(sdk.StatusUpgraded))
		Expect(os.ReadFile(binary)).To(Equal([]byte("AppImage fixture")))

		Expect(run("", sdk.CommandUninstall)).To(Equal(sdk.StatusRemoved))
		Expect(binary).NotTo(BeAnExistingFile())
		Expect(entry).NotTo(BeAnExistingFile())
		Expect(run("", sdk.CommandUninstall)).To(Equal(sdk.StatusNotInstalled))

		Expect(second.homes).To(HaveLen(6))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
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
