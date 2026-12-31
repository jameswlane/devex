package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

const invokingUserEnvFile = "DEVEX_INVOKING_USER_ENV_FILE"

// userAdapter stands in for sudo: it records each plan, and answers the plugin's
// second copy with events.
type userAdapter struct {
	plans     []sdk.ExecutionPlan
	events    []sdk.Event
	err       error
	refuseDir string
	envFile   string
	env       map[string]string
}

func (a *userAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Name == "true" {
		if a.refuseDir != "" && plan.Dir == a.refuseDir {
			return errors.New("cd: permission denied")
		}
		return nil
	}
	a.plans = append(a.plans, plan)
	for _, entry := range plan.Env {
		if path, ok := strings.CutPrefix(entry, invokingUserEnvFile+"="); ok {
			a.envFile = path
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(data, &a.env); err != nil {
				return err
			}
		}
	}
	var lines bytes.Buffer
	for _, event := range a.events {
		if err := json.NewEncoder(&lines).Encode(event); err != nil {
			return err
		}
	}
	response := plan.Args[slices.Index(plan.Args, "--response")+1]
	return errors.Join(os.WriteFile(response, lines.Bytes(), 0o600), a.err)
}

var _ = Describe("RunAsInvokingUser", func() {
	var (
		rootHome, aliceHome, cwd string
		adapter                  *userAdapter
	)
	accounts := map[string]*user.User{}

	runAs := func(elevated bool, name string) {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    elevated,
				CurrentUser: func() (*user.User, error) { return accounts[name], nil },
				LookupUser: func(name string) (*user.User, error) {
					if account, ok := accounts[name]; ok {
						return account, nil
					}
					return nil, user.UnknownUserError(name)
				},
				Getenv: os.Getenv,
			}
		}
	}
	install := func() sdk.Request {
		return sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "tool"}).Build()
	}

	BeforeEach(func() {
		rootHome, aliceHome, cwd = GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
		accounts["root"] = &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		accounts["alice"] = &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}
		testhost.SetHome(GinkgoT(), rootHome)
		GinkgoT().Chdir(cwd)
		var err error
		cwd, err = os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("SUDO_USER", "alice")
		GinkgoT().Setenv(invokingUserEnvFile, "")

		adapter = &userAdapter{events: []sdk.Event{
			{Type: sdk.EventProgress, Item: "tool", Message: "installing", Percent: 40},
			{Type: sdk.EventResult, Item: "tool", Status: sdk.StatusInstalled},
		}}
		original := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = original })
		sdk.DefaultPrivilegeAdapter = adapter
		runAs(true, "root")
	})

	Describe("UseOwnHome", func() {
		BeforeEach(func() { GinkgoT().Setenv("HOME", aliceHome) })

		It("restores root's home when sudo preserved the caller's HOME", func() {
			Expect(sdk.UseOwnHome()).To(Succeed())
			Expect(os.Getenv("HOME")).To(Equal(rootHome))
		})

		It("leaves plain root's chosen HOME alone", func() {
			GinkgoT().Setenv("SUDO_USER", "")
			Expect(sdk.UseOwnHome()).To(Succeed())
			Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		})

		It("returns a failed account lookup without changing HOME", func() {
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{Elevated: true, Getenv: os.Getenv,
					CurrentUser: func() (*user.User, error) { return nil, os.ErrPermission },
				}
			}
			Expect(sdk.UseOwnHome()).To(MatchError(os.ErrPermission))
			Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		})
	})

	It("runs the plugin again as the user who ran sudo, in the same directory", func() {
		var response, stderr bytes.Buffer
		results, handled, err := sdk.RunAsInvokingUser(context.Background(), install(), sdk.NewEventEmitter(&response, &stderr))
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusInstalled}}))

		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Name).To(Equal(exe))
		Expect(adapter.plans[0].SwitchUser).To(BeTrue())
		Expect(adapter.plans[0].IntendedUser.HomeDir).To(Equal(aliceHome))
		Expect(adapter.plans[0].Dir).To(Equal(cwd))
		Expect(response.String()).To(ContainSubstring(`"message":"installing"`))
		Expect(stderr.String()).To(BeEmpty(), "the second copy already printed its progress")
	})

	It("works from a directory the user cannot enter", func() {
		testhost.SkipOnWindows(GinkgoT(), "there is no sudo, and no / to work in")
		adapter.refuseDir = cwd
		_, _, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans[0].Dir).To(Equal("/"))
	})

	It("hands over the environment without showing it on the command line or keeping it", func() {
		chosen := GinkgoT().TempDir()
		GinkgoT().Setenv("GITHUB_TOKEN", "secret-token")
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(rootHome, ".local", "share"))
		GinkgoT().Setenv("XDG_STATE_HOME", chosen)
		GinkgoT().Setenv("SHELL", "/bin/root-shell")
		_, _, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(strings.Join(append(adapter.plans[0].Env, adapter.plans[0].Args...), " ")).NotTo(ContainSubstring("secret-token"))
		Expect(adapter.env).To(HaveKeyWithValue("GITHUB_TOKEN", "secret-token"))
		Expect(adapter.env).To(HaveKeyWithValue("XDG_STATE_HOME", chosen))
		for _, name := range []string{"HOME", "SHELL", "PATH", "SUDO_USER", "XDG_DATA_HOME"} {
			Expect(adapter.env).NotTo(HaveKey(name))
		}
		Expect(filepath.Dir(adapter.envFile)).NotTo(BeADirectory())
	})

	It("restores the environment in the second copy, which handles the request itself", func() {
		runAs(false, "alice")
		testhost.SetHome(GinkgoT(), aliceHome)
		GinkgoT().Setenv("GITHUB_TOKEN", "")
		file := filepath.Join(GinkgoT().TempDir(), "env.json")
		Expect(os.WriteFile(file, []byte(`{"GITHUB_TOKEN":"secret-token","XDG_STATE_HOME":"/chosen"}`), 0o600)).To(Succeed())
		for _, name := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
			GinkgoT().Setenv(name, "")
		}
		// As when sudoers keeps root's folder.
		GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(rootHome, ".config"))
		GinkgoT().Setenv(invokingUserEnvFile, file)

		_, handled, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeFalse())
		Expect(adapter.plans).To(BeEmpty())
		Expect(os.Getenv("GITHUB_TOKEN")).To(Equal("secret-token"))
		Expect(os.Getenv("XDG_STATE_HOME")).To(Equal("/chosen"))
		Expect(os.Getenv("XDG_CONFIG_HOME")).To(BeEmpty())
		Expect(os.Getenv(invokingUserEnvFile)).To(BeEmpty())
		Expect(os.UserHomeDir()).To(Equal(aliceHome))
	})

	It("does not take an environment as root", func() {
		GinkgoT().Setenv("SUDO_USER", "")
		GinkgoT().Setenv("GITHUB_TOKEN", "")
		file := filepath.Join(GinkgoT().TempDir(), "env.json")
		Expect(os.WriteFile(file, []byte(`{"GITHUB_TOKEN":"someone-else"}`), 0o600)).To(Succeed())
		GinkgoT().Setenv(invokingUserEnvFile, file)
		_, _, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Getenv("GITHUB_TOKEN")).To(BeEmpty())
	})

	DescribeTable("leaves the request to the plugin and keeps root's home",
		func(sudoUser string, req sdk.Request) {
			GinkgoT().Setenv("SUDO_USER", sudoUser)
			_, handled, err := sdk.RunAsInvokingUser(context.Background(), req, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeFalse())
			Expect(adapter.plans).To(BeEmpty())
			Expect(os.UserHomeDir()).To(Equal(rootHome))
		},
		Entry("as plain root", "", sdktest.NewRequest(sdk.CommandInstall).Build()),
		Entry("when root ran sudo", "root", sdktest.NewRequest(sdk.CommandInstall).Build()),
		Entry("at system scope", "alice", sdktest.NewRequest(sdk.CommandInstall).Scope("system").Build()),
	)

	DescribeTable("handles a request that changes nothing in process, with the user's home",
		func(req sdk.Request) {
			_, handled, err := sdk.RunAsInvokingUser(context.Background(), req, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(handled).To(BeFalse())
			Expect(adapter.plans).To(BeEmpty())
			Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		},
		Entry("dry run", sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Build()),
		Entry("schema", sdktest.NewRequest(sdk.CommandSchema).Build()),
	)

	It("describes as the user, although the CLI marks a description as a dry run", func() {
		adapter.events = []sdk.Event{{Type: sdk.EventResult, Item: "tool", Status: sdk.StatusPlanned}}
		_, handled, err := sdk.RunAsInvokingUser(context.Background(), sdktest.NewRequest(sdk.CommandDescribe).DryRun(true).Build(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(handled).To(BeTrue())
		Expect(adapter.plans).To(HaveLen(1))
	})

	It("keeps the answer that a command has no description", func() {
		adapter.events, adapter.err = nil, exitError(sdk.DescribeUnsupportedExitCode)
		_, handled, err := sdk.RunAsInvokingUser(context.Background(), sdktest.NewRequest(sdk.CommandDescribe).Build(), nil)
		Expect(handled).To(BeTrue())
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
	})

	It("returns the second copy's results when it fails", func() {
		adapter.events = []sdk.Event{{Type: sdk.EventResult, Item: "tool", Status: sdk.StatusFailed, Error: "no such version"}}
		adapter.err = exitError(1)
		results, handled, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(handled).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("no such version")))
		Expect(results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusFailed, Error: "no such version"}}))
	})

	It("fails every item when the second copy never answered", func() {
		adapter.events, adapter.err = nil, exitError(1)
		results, handled, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(handled).To(BeTrue())
		Expect(err).To(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Status).To(Equal(sdk.StatusFailed))
	})

	It("fails instead of using root's home when the account does not exist", func() {
		GinkgoT().Setenv("SUDO_USER", "ghost")
		_, handled, err := sdk.RunAsInvokingUser(context.Background(), install(), nil)
		Expect(handled).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("ghost")))
		Expect(adapter.plans).To(BeEmpty())
	})
})

type exitError int

func (e exitError) Error() string { return "exit status" }
func (e exitError) ExitCode() int { return int(e) }

var _ = Describe("CheckHomePath", func() {
	var account sdk.UserIdentity

	BeforeEach(func() {
		account = sdk.UserIdentity{HomeDir: GinkgoT().TempDir()}
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
	})

	It("expands only the account's tilde and finds the nearest existing directory", func() {
		for _, dir := range []string{"~", "~/missing/bin", `~\missing`, account.HomeDir} {
			parent, inside := account.CheckHomePath(dir)
			Expect(inside).To(BeTrue(), dir)
			Expect(parent).To(Equal(account.HomeDir))
		}
	})

	It("resolves relative directories against the working directory", func() {
		GinkgoT().Chdir(account.HomeDir)
		parent, inside := account.CheckHomePath("prefix")
		Expect(inside).To(BeTrue())
		Expect(parent).To(BeADirectory())
	})

	It("excludes empty paths, siblings, escapes, and a filesystem root", func() {
		for _, dir := range []string{"", account.HomeDir + "-other", "~/../outside", os.Getenv("HOME")} {
			_, inside := account.CheckHomePath(dir)
			Expect(inside).To(BeFalse(), dir)
		}
		volume := sdk.UserIdentity{HomeDir: filepath.VolumeName(account.HomeDir) + string(filepath.Separator)}
		_, inside := volume.CheckHomePath(account.HomeDir)
		Expect(inside).To(BeFalse())
	})

	It("matches the home and an alias of a nested directory before the prefix exists", func() {
		target := account.HomeDir
		account.HomeDir = filepath.Join(GinkgoT().TempDir(), "home")
		testhost.Symlink(GinkgoT(), target, account.HomeDir)
		alias := filepath.Join(GinkgoT().TempDir(), "data")
		data := filepath.Join(target, "data")
		Expect(os.Mkdir(data, 0o750)).To(Succeed())
		testhost.Symlink(GinkgoT(), data, alias)
		for _, dir := range []string{target, alias} {
			parent, inside := account.CheckHomePath(filepath.Join(dir, "missing", "bin"))
			Expect(inside).To(BeTrue())
			Expect(parent).To(Equal(dir))
		}
	})

	It("keeps paths spelled inside the home even when a link points out", func() {
		link := filepath.Join(account.HomeDir, "packages")
		testhost.Symlink(GinkgoT(), GinkgoT().TempDir(), link)
		_, inside := account.CheckHomePath(link)
		Expect(inside).To(BeTrue())
	})
})
