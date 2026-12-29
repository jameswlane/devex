package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakePrivilegeAdapter struct {
	plans  []sdk.ExecutionPlan
	events []sdk.Event
	runErr error
}

func (f *fakePrivilegeAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	f.plans = append(f.plans, plan)
	var respPath string
	for i := 0; i+1 < len(plan.Args); i++ {
		if plan.Args[i] == "--response" {
			respPath = plan.Args[i+1]
			break
		}
	}
	if respPath != "" && len(f.events) > 0 {
		file, err := os.OpenFile(respPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		for _, event := range f.events {
			line, err := json.Marshal(event)
			if err != nil {
				_ = file.Close()
				return err
			}
			if _, err := file.Write(append(line, '\n')); err != nil {
				_ = file.Close()
				return err
			}
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return f.runErr
}

var _ = Describe("invoking user privilege dispatch", func() {
	var (
		rootHome  string
		aliceHome string
		adapter   *fakePrivilegeAdapter
	)

	setResolver := func(elevated bool, current *user.User, lookup map[string]*user.User) {
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: elevated,
				CurrentUser: func() (*user.User, error) {
					return current, nil
				},
				LookupUser: func(name string) (*user.User, error) {
					if u, ok := lookup[name]; ok {
						return u, nil
					}
					return nil, user.UnknownUserError(name)
				},
				Getenv: os.Getenv,
			}
		}
	}

	BeforeEach(func() {
		rootHome = GinkgoT().TempDir()
		aliceHome = GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), rootHome)
		GinkgoT().Setenv("SUDO_USER", "")
		GinkgoT().Setenv("DEVEX_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")

		origResolver := sdk.NewPrivilegeResolver
		origAdapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = origResolver
			sdk.DefaultPrivilegeAdapter = origAdapter
		})

		adapter = &fakePrivilegeAdapter{}
		sdk.DefaultPrivilegeAdapter = adapter
	})

	DescribeTable("re-executes write commands as the invoking user under sudo",
		func(req sdk.Request, expectedItem string) {
			root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
			alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
			setResolver(true, root, map[string]*user.User{"alice": alice})

			customDataDir := GinkgoT().TempDir()
			GinkgoT().Setenv("SUDO_USER", "alice")
			GinkgoT().Setenv("DEVEX_DATA_DIR", customDataDir)

			childData := json.RawMessage(`{"owner":"alice","delegated":true}`)
			adapter.events = []sdk.Event{{
				Type:   sdk.EventResult,
				Item:   expectedItem,
				Status: sdk.StatusInstalled,
				Data:   childData,
			}}

			resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).NotTo(HaveOccurred())

			Expect(adapter.plans).To(HaveLen(1))
			plan := adapter.plans[0]
			Expect(plan.SwitchUser).To(BeTrue())
			Expect(plan.IntendedUser).To(Equal(&sdk.UserIdentity{
				Username: "alice",
				UID:      "1000",
				GID:      "1000",
				HomeDir:  aliceHome,
			}))
			Expect(plan.Dir).To(Equal(aliceHome))
			Expect(plan.Env).To(ContainElement("DEVEX_DATA_DIR=" + customDataDir))

			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(expectedItem))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Data).To(MatchJSON(childData))

			Expect(os.ReadDir(aliceHome)).To(BeEmpty())
			Expect(os.ReadDir(rootHome)).To(BeEmpty())
		},
		Entry("setup",
			sdktest.NewRequest("setup").Settings(map[string]any{"shell": "zsh"}).Build(),
			"zsh",
		),
		Entry("backup",
			sdktest.NewRequest("backup").Settings(map[string]any{"shell": "zsh"}).Build(),
			"zsh",
		),
		Entry("oh-my-zsh",
			sdktest.NewRequest(ohMyZshCommand).Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).Build(),
			"install",
		),
	)

	It("passes on a chosen XDG_DATA_HOME but not root's", func() {
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		setResolver(true, root, map[string]*user.User{"alice": alice})
		GinkgoT().Setenv("SUDO_USER", "alice")
		adapter.events = []sdk.Event{{Type: sdk.EventResult, Item: "zsh", Status: sdk.StatusInstalled}}
		req := sdktest.NewRequest("backup").Settings(map[string]any{"shell": "zsh"}).Build()

		chosen := GinkgoT().TempDir()
		for _, dataHome := range []string{filepath.Join(rootHome, ".local", "share"), chosen} {
			GinkgoT().Setenv("XDG_DATA_HOME", dataHome)
			_, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
		}

		Expect(adapter.plans).To(HaveLen(2))
		Expect(adapter.plans[0].Env).NotTo(ContainElement(HavePrefix("XDG_DATA_HOME=")))
		Expect(adapter.plans[1].Env).To(ContainElement("XDG_DATA_HOME=" + chosen))
	})

	It("returns the child's results alongside the error when the child fails", func() {
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		setResolver(true, root, map[string]*user.User{"alice": alice})
		GinkgoT().Setenv("SUDO_USER", "alice")

		partialData := json.RawMessage(`{"undo":[{"kind":"oh-my-zsh","path":"/home/alice/.oh-my-zsh"}]}`)
		adapter.events = []sdk.Event{{
			Type:   sdk.EventResult,
			Item:   "install",
			Status: sdk.StatusFailed,
			Data:   partialData,
			Error:  "defaults dir blocked",
		}}
		adapter.runErr = errors.New("exit status 1")

		req := sdktest.NewRequest(ohMyZshCommand).
			Item(sdk.PackagesItem{ID: "install", Packages: []string{"install"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("defaults dir blocked")))
		Expect(adapter.plans).To(HaveLen(1))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Data).To(MatchJSON(partialData))
	})

	It("runs in process as plain root when SUDO_USER is empty", func() {
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		setResolver(true, root, nil)

		req := sdktest.NewRequest("setup").
			Settings(map[string]any{"shell": "zsh"}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(BeEmpty())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(filepath.Join(rootHome, ".zshrc")).To(BeAnExistingFile())
	})

	It("runs in process when unelevated", func() {
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		setResolver(false, alice, map[string]*user.User{"alice": alice})
		testhost.SetHome(GinkgoT(), aliceHome)

		req := sdktest.NewRequest("setup").
			Settings(map[string]any{"shell": "zsh"}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(BeEmpty())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(filepath.Join(aliceHome, ".zshrc")).To(BeAnExistingFile())
	})

	It("keeps a dry run of setup under sudo in process and reports the invoking user's rc file", func() {
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		setResolver(true, root, map[string]*user.User{"alice": alice})
		GinkgoT().Setenv("SUDO_USER", "alice")

		req := sdktest.NewRequest("setup").
			Settings(map[string]any{"shell": "zsh"}).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), NewShellPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(BeEmpty())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))

		var data map[string]any
		Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
		Expect(data["config_file"]).To(Equal(filepath.Join(aliceHome, ".zshrc")))
		Expect(filepath.Join(aliceHome, ".zshrc")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(rootHome, ".zshrc")).NotTo(BeAnExistingFile())
	})
})
