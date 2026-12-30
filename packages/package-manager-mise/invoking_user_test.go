package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// userCopy stands in for the plugin's second copy, which runs as the user.
type userCopy struct {
	homes    []string
	requests []sdk.Request
	// installed and refusal answer the question whether the tool is installed.
	installed sdk.ResultStatus
	refusal   error
}

func (u *userCopy) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		return nil // the check of the working directory
	}
	data, err := os.ReadFile(plan.Args[slices.Index(plan.Args, "--request")+1])
	if err != nil {
		return err
	}
	var req sdk.Request
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}
	u.homes = append(u.homes, plan.IntendedUser.HomeDir)
	u.requests = append(u.requests, req)
	status := sdk.StatusInstalled
	if req.Command == sdk.CommandIsInstalled {
		if u.refusal != nil {
			return u.refusal
		}
		status = u.installed
	}
	result, err := json.Marshal(sdk.Event{Type: sdk.EventResult, Item: "Node.js", Status: status})
	if err != nil {
		return err
	}
	return os.WriteFile(plan.Args[slices.Index(plan.Args, "--response")+1], append(result, '\n'), 0o600)
}

var _ = Describe("Under sudo (#1567)", func() {
	var (
		rootHome, aliceHome string
		second              *userCopy
		recorder            *sdktest.Recorder
	)
	node := main.MiseItem{
		ID:    "Node.js",
		Tools: []main.MiseToolSpec{{Tool: "node", Version: "22"}},
		RuntimeDeps: []main.MiseRuntimeDep{{
			Library:  "libatomic.so.1",
			Packages: map[string]string{"apt": "libatomic1"},
		}},
	}

	BeforeEach(func() {
		// The recorder sets its own home and privilege adapter, so it comes first.
		recorder = sdktest.NewRecorder(GinkgoT(), "mise", "apt-get")
		rootHome, aliceHome = GinkgoT().TempDir(), GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), rootHome)
		GinkgoT().Setenv("SUDO_USER", "alice")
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
		second = &userCopy{installed: sdk.StatusNotInstalled}
		sdk.DefaultPrivilegeAdapter = second
		DeferCleanup(main.SetTargetOS("linux"))
		DeferCleanup(main.SetLibrarySearchDirs([]string{GinkgoT().TempDir()}))
		DeferCleanup(main.SetLdconfigPaths(nil))
	})

	DescribeTable("hands the command to the user who ran sudo and runs no mise as root",
		func(command string, items ...any) {
			_, err := sdktest.RunProvider(context.Background(), main.NewMisePlugin(), sdktest.NewRequest(command).Items(items...).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(second.homes).To(HaveEach(aliceHome))
			Expect(second.requests[len(second.requests)-1].Command).To(Equal(command))
			Expect(recorder.Calls("mise")).To(BeEmpty())
			Expect(os.ReadDir(rootHome)).To(BeEmpty())
		},
		Entry("install mise", sdk.CommandEnsureInstalled),
		Entry("install", sdk.CommandInstall, node),
		Entry("uninstall", sdk.CommandUninstall, node),
		Entry("upgrade", sdk.CommandUpgrade, node),
		Entry("is-installed", sdk.CommandIsInstalled, node),
		Entry("list", sdk.CommandList),
	)

	It("installs a tool's system library as root first, because the user may need a password", func() {
		_, err := sdktest.RunProvider(context.Background(), main.NewMisePlugin(), miseItemReq(sdk.CommandInstall, node))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("apt-get")).To(HaveLen(1))
		Expect(recorder.Calls("apt-get")[0].Args).To(Equal([]string{"install", "-y", "libatomic1"}))
		Expect(second.requests).To(HaveLen(2))
		Expect(second.requests[1].Command).To(Equal(sdk.CommandInstall))
		// Without runtime_deps the user's copy cannot install the library itself.
		var item main.MiseItem
		Expect(json.Unmarshal(second.requests[1].Items[0], &item)).To(Succeed())
		Expect(item.RuntimeDeps).To(BeEmpty())
		Expect(item.ID).To(Equal(node.ID))
		Expect(item.Tools).To(Equal(node.Tools))
	})

	It("installs no system library for a tool that is there already", func() {
		second.installed = sdk.StatusInstalled
		_, err := sdktest.RunProvider(context.Background(), main.NewMisePlugin(), miseItemReq(sdk.CommandEnsureInstalled, node))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	It("installs no system library before the user's mise refuses the project", func() {
		second.refusal = errors.New("no mise config in this project")
		_, _ = sdktest.RunProvider(context.Background(), main.NewMisePlugin(), miseItemReq(sdk.CommandInstall, node))
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(second.requests[len(second.requests)-1].Command).To(Equal(sdk.CommandInstall))
	})

	It("installs no system library for a request it refuses", func() {
		bad := node
		bad.Tools = []main.MiseToolSpec{{Tool: "node; rm -rf /"}}
		_, _ = sdktest.RunProvider(context.Background(), main.NewMisePlugin(), miseItemReq(sdk.CommandInstall, bad))
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	DescribeTable("keeps root's own home",
		func(sudoUser, scope string) {
			GinkgoT().Setenv("SUDO_USER", sudoUser)
			_, err := sdktest.RunProvider(context.Background(), main.NewMisePlugin(),
				sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(node).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(second.homes).To(BeEmpty())
			Expect(recorder.Calls("mise")).To(Equal([]sdktest.Call{{Args: []string{"use", "--global", "node@22"}}}))
			Expect(os.UserHomeDir()).To(Equal(rootHome))
		},
		Entry("as plain root", "", ""),
		Entry("at system scope", "alice", "system"),
	)
})
