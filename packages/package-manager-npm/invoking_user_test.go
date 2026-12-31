package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// userCopy stands in for the plugin's second copy, which runs as the user.
type userCopy struct {
	homes    []string
	commands []string
	probes   []sdk.ExecutionPlan
	prefix   string
	probeErr error
	writeErr error
	copyErr  error
	provider sdk.RequestHandler
	cancel   context.CancelFunc
	asked    int  // how often mise was asked for its npm
	deadNPM  bool // mise has no Node.js left for its npm shim
}

func (u *userCopy) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	u.probes = append(u.probes, plan)
	switch plan.Name {
	case "npm":
		if u.cancel != nil {
			u.cancel()
		}
		if data, err := fs.ReadFile(os.DirFS(plan.IntendedUser.HomeDir), ".npmrc"); err == nil {
			u.prefix = strings.TrimPrefix(strings.TrimSpace(string(data)), "prefix=")
		}
		_, err := io.WriteString(streams.Stdout, u.prefix+"\n")
		return errors.Join(err, u.probeErr)
	case "test":
		return u.writeErr
	case "true":
		return nil // the check of the working directory
	case "mise":
		u.asked++
		if u.deadNPM {
			return errors.New("npm is not currently active")
		}
		return nil
	}
	req, err := sdktest.PlanRequest(plan)
	if err != nil {
		return err
	}
	u.homes = append(u.homes, plan.IntendedUser.HomeDir)
	u.commands = append(u.commands, req.Command)
	if u.provider != nil {
		defer GinkgoT().Setenv("HOME", os.Getenv("HOME"))
		GinkgoT().Setenv("HOME", plan.IntendedUser.HomeDir)
		Expect(sdk.RunWithContext(ctx, u.provider, plan.Args, streams.Stdout, streams.Stderr)).To(BeZero())
		return nil
	}
	return errors.Join(sdktest.Respond(plan, sdk.Event{Type: sdk.EventResult, Item: "marked", Status: sdk.StatusInstalled}), u.copyErr)
}

var _ = Describe("Under sudo", func() {
	var (
		rootHome, aliceHome string
		second              *userCopy
		recorder            *sdktest.Recorder
	)

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "there is no sudo")
		recorder = sdktest.NewRecorder(GinkgoT(), "npm")
		for _, name := range []string{"MISE_SHIMS_DIR", "MISE_DATA_DIR"} {
			GinkgoT().Setenv(name, "")
		}
		second = &userCopy{}
		rootHome, aliceHome = sdktest.UnderSudo(GinkgoT(), second)
	})

	request := func(command, dir string) sdk.Request {
		b := sdktest.NewRequest(command).Settings(NPMSettings{GlobalDir: dir})
		if command != sdk.CommandList {
			b.Item(NPMItem{ItemBase: sdk.ItemBase{ID: "marked"}, Package: "marked"})
		}
		return b.Build()
	}
	run := func(dir string) {
		_, err := NewNPMPlugin().ExecuteRequest(context.Background(), request(sdk.CommandIsInstalled, dir), nil)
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
		run("")
		Expect(second.homes).To(Equal([]string{aliceHome}))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	It("keeps using the npm on PATH when mise provides none", func() {
		run("")
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("keeps using the npm on PATH when mise's shim no longer works", func() {
		miseNPM()
		second.deadNPM = true
		run("")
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
		run("")
		Expect(second.homes).To(BeEmpty())
		Expect(recorder.Calls("npm")).NotTo(BeEmpty())
	})

	It("uses Alice's tilde prefix for the entire package lifecycle", func(ctx SpecContext) {
		second.provider = NewNPMPlugin().provider
		prefix := filepath.Join(aliceHome, ".npm-global")
		list := []string{"ls", "-g", "--prefix", prefix, "--json", "--depth=0"}
		commands := []string{sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandIsInstalled,
			sdk.CommandList, sdk.CommandUpgrade, sdk.CommandUninstall}
		for _, cmd := range commands {
			if cmd == sdk.CommandEnsureInstalled {
				recorder.Script("npm", list, sdktest.Response{Stdout: `{"dependencies":{"marked":{"version":"15.0.7"}}}`})
			}
			results, err := NewNPMPlugin().ExecuteRequest(ctx, request(cmd, "~/.npm-global"), nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(second.homes).To(HaveEach(Equal(aliceHome)))
			if cmd == sdk.CommandEnsureInstalled {
				Expect(results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			}
		}
		Expect(second.commands).To(Equal(commands))
		Expect(recorder.Calls("npm")).To(ContainElement(sdktest.Call{Args: list}))
	})

	DescribeTable("routes an explicit home prefix without consulting mise", func(alias bool) {
		home := aliceHome
		if alias {
			home = filepath.Join(GinkgoT().TempDir(), "link")
			testhost.Symlink(GinkgoT(), aliceHome, home)
		}
		miseNPM()
		run(filepath.Join(home, ".npm-global"))
		Expect(second.asked).To(BeZero())
		Expect(second.homes).To(Equal([]string{aliceHome}))
	}, Entry("absolute", false), Entry("through a symlink", true))

	It("passes only paths on the npm prefix command line", func() {
		second.prefix = filepath.Join(aliceHome, ".npm-global")
		GinkgoT().Setenv("NPM_TOKEN", "private")
		GinkgoT().Setenv("npm_config_registry", "https://example.test")
		expected := []string{"PATH=" + os.Getenv("PATH")}
		for _, key := range []string{"prefix", "userconfig", "globalconfig"} {
			for _, name := range []string{"npm_config_" + key, strings.ToUpper("npm_config_" + key)} {
				value := filepath.Join(aliceHome, key)
				GinkgoT().Setenv(name, value)
				expected = append(expected, name+"="+value)
			}
		}
		run("")
		Expect(second.homes).To(Equal([]string{aliceHome}))
		Expect(second.probes).To(HaveLen(4))
		probe := second.probes[1]
		Expect(probe.Name).To(Equal("npm"))
		Expect(probe.Args).To(Equal([]string{"prefix", "-g"}))
		Expect(probe.IntendedUser.HomeDir).To(Equal(aliceHome))
		Expect(probe.Privilege.Scope).To(Equal(sdk.ScopeUser))
		Expect(probe.Dir).To(Equal(second.probes[0].Dir))
		Expect(probe.Env).To(ConsistOf(expected))
	})

	It("asks npm for the prefix from the invoking account's .npmrc", func() {
		Expect(os.WriteFile(filepath.Join(aliceHome, ".npmrc"), []byte("prefix=~/.npm-global\n"), 0o600)).To(Succeed())
		run("")
		Expect(second.homes).To(Equal([]string{aliceHome}))
	})

	DescribeTable("checks the prefix reported by npm", func(probeErr, writeErr error, asUser bool) {
		second.prefix = GinkgoT().TempDir()
		second.probeErr, second.writeErr = probeErr, writeErr
		GinkgoT().Setenv("npm_config_prefix", "")
		run("")
		if probeErr != nil {
			Expect(second.probes).To(ContainElement(HaveField("Name", "npm")))
			Expect(second.probes).NotTo(ContainElement(HaveField("Name", "test")))
		} else {
			Expect(second.probes).To(ContainElement(And(HaveField("Name", "test"), HaveField("Args", []string{"-w", second.prefix}))))
		}
		if asUser {
			Expect(second.homes).To(Equal([]string{aliceHome}))
			Expect(recorder.Calls("npm")).To(BeEmpty())
		} else {
			Expect(second.homes).To(BeEmpty())
			Expect(recorder.Calls("npm")).NotTo(BeEmpty())
			Expect(os.Getenv("npm_config_prefix")).To(Equal(second.prefix), "root installs where the user's npm would")
		}
	},
		Entry("system prefix", nil, os.ErrPermission, false),
		Entry("writable Homebrew prefix", nil, nil, true),
		Entry("failed probe, so that the user's npm says why", errors.New("bad configuration"), os.ErrPermission, true),
	)

	DescribeTable("uses root's HOME without asking npm for the prefix", func(system bool) {
		GinkgoT().Setenv("HOME", aliceHome)
		second.writeErr = os.ErrPermission
		script := []byte("#!/bin/sh\n: > \"$HOME/npm-ran\"\n")
		Expect(os.WriteFile(filepath.Join(os.Getenv("PATH"), "npm"), script, 0o600)).To(Succeed())
		req := request(sdk.CommandIsInstalled, "/opt/npm")
		if system {
			req.Options.Scope = string(sdk.ScopeSystem)
		}
		_, err := NewNPMPlugin().ExecuteRequest(context.Background(), req, nil)
		Expect(err).NotTo(HaveOccurred())
		if system {
			Expect(second.probes).To(BeEmpty())
		} else {
			Expect(second.probes).To(HaveExactElements(HaveField("Name", "test")))
		}
		Expect(filepath.Join(rootHome, "npm-ran")).To(BeAnExistingFile())
	}, Entry("protected global_dir", false), Entry("system scope", true))

	DescribeTable("checks the existing parent outside the home", func(mise, writable bool) {
		if mise {
			miseNPM()
		}
		parent := GinkgoT().TempDir()
		if !writable {
			second.writeErr = os.ErrPermission
		}
		run(filepath.Join(parent, "missing", "npm"))
		Expect(second.probes).To(ContainElement(And(HaveField("Name", "test"), HaveField("Args", []string{"-w", parent}), HaveField("Privilege.Scope", sdk.ScopeUser))))
		Expect(len(second.homes) == 1).To(Equal(writable))
		Expect(len(recorder.Calls("npm")) == 0).To(Equal(writable))
	},
		Entry("writable with mise", true, true),
		Entry("protected with mise", true, false),
		Entry("writable without mise", false, true),
		Entry("protected without mise", false, false),
	)

	It("keeps mise when root has no npm for a protected prefix", func() {
		miseNPM()
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		second.writeErr = os.ErrPermission
		run("/usr/local")
		Expect(second.homes).To(Equal([]string{aliceHome}))
	})

	It("plans without mise or any probe", func(ctx SpecContext) {
		req := request(sdk.CommandInstall, "")
		req.Options.DryRun = true
		results, err := NewNPMPlugin().ExecuteRequest(ctx, req, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(HaveEach(HaveField("Status", sdk.StatusPlanned)))
		Expect(os.Getenv("HOME")).To(Equal(aliceHome))
		Expect(second.probes).To(BeEmpty())
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	DescribeTable("gives a dry run the real answer from the user's npm", func(ctx SpecContext, cmd string) {
		req := request(cmd, "~/.npm-global")
		req.Options.DryRun = true
		results, err := NewNPMPlugin().ExecuteRequest(ctx, req, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(HaveEach(HaveField("Status", sdk.StatusInstalled)))
		Expect(second.homes).To(Equal([]string{aliceHome}))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	}, Entry("status", sdk.CommandIsInstalled), Entry("list", sdk.CommandList))

	DescribeTable("avoids account probes for metadata", func(cmd string) {
		miseNPM()
		req := sdktest.NewRequest(cmd).TargetCommand(sdk.CommandInstall).Build()
		_, _ = NewNPMPlugin().ExecuteRequest(context.Background(), req, nil)
		Expect(second.probes).To(BeEmpty())
	}, Entry("describe", sdk.CommandDescribe), Entry("schema", sdk.CommandSchema), Entry("item-from-operand", sdk.CommandItemFromOperand))

	DescribeTable("expands tilde in root's home", func(sudoUser, scope string) {
		miseNPM()
		GinkgoT().Setenv("SUDO_USER", sudoUser)
		req := request(sdk.CommandIsInstalled, "~/npm")
		req.Options.Scope = scope
		_, err := NewNPMPlugin().ExecuteRequest(context.Background(), req, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.probes).To(BeEmpty())
		Expect(recorder.Calls("npm")).To(ContainElement(HaveField("Args", ContainElement(filepath.Join(rootHome, "npm")))))
	}, Entry("plain root", "", ""), Entry("sudo from root", "root", ""), Entry("system scope", "alice", "system"))

	It("returns cancellation during prefix lookup without falling back to root", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		second.cancel = cancel
		_, err := NewNPMPlugin().ExecuteRequest(ctx, request(sdk.CommandIsInstalled, ""), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})

	It("returns the user copy's failure", func(ctx SpecContext) {
		second.copyErr = errors.New("npm unavailable for Alice")
		_, err := NewNPMPlugin().ExecuteRequest(ctx, request(sdk.CommandInstall, "~"), nil)
		Expect(err).To(MatchError(ContainSubstring(second.copyErr.Error())))
		Expect(recorder.Calls("npm")).To(BeEmpty())
	})
})

var _ = It("reports a blocked npm prefix without ruling out sudo", func() {
	message := prefixNotWritableError("/opt/npm").Error()
	Expect(message).To(ContainSubstring("not writable"))
	Expect(message).NotTo(ContainSubstring("never runs"))
})
