package main

import (
	"context"
	"encoding/json"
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

type pnpmSudo struct {
	calls      []string
	writeCheck []string
	denyWrite  bool
	cancel     context.CancelFunc
	failure    error
	env        map[string]string
	request    sdk.Request
}

func (s *pnpmSudo) Run(ctx context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	Expect(plan.IntendedUser.Username).To(Equal("alice"))
	Expect(plan.Privilege.Scope).To(Equal(sdk.ScopeUser))
	s.calls = append(s.calls, plan.Name)
	switch plan.Name {
	case "true":
		return nil
	case "test":
		s.writeCheck = plan.Args
		if s.cancel != nil {
			s.cancel()
			return ctx.Err()
		}
		if s.denyWrite {
			return os.ErrPermission
		}
		return nil
	}
	req, err := sdktest.PlanRequest(plan)
	Expect(err).NotTo(HaveOccurred())
	s.request = req
	for _, assignment := range plan.Env {
		if path, ok := strings.CutPrefix(assignment, "DEVEX_INVOKING_USER_ENV_FILE="); ok {
			data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
			Expect(err).NotTo(HaveOccurred())
			Expect(json.Unmarshal(data, &s.env)).To(Succeed())
		}
	}
	if s.failure != nil {
		return s.failure
	}
	if req.Command == sdk.CommandEnsureInstalled {
		testhost.SetHome(GinkgoT(), plan.IntendedUser.HomeDir)
		code := sdk.RunWithContext(ctx, NewPNPMPlugin().provider, plan.Args, io.Discard, os.Stderr)
		Expect(code).To(BeZero())
		return nil
	}
	return sdktest.Respond(plan, sdk.Event{Type: sdk.EventResult, Item: "marked", Status: sdk.StatusInstalled})
}

var _ = Describe("pnpm under sudo", func() {
	var (
		sudo       *pnpmSudo
		root, home string
		fake       *sdktest.Recorder
		plugin     *PNPMPlugin
	)

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "requires sudo")
		GinkgoT().Setenv("PNPM_HOME", "")
		fake = sdktest.NewRecorder(GinkgoT(), "pnpm")
		sudo = &pnpmSudo{}
		root, home = sdktest.UnderSudo(GinkgoT(), sudo)
		plugin = NewPNPMPlugin()
	})

	check := func(dir string) sdk.Request {
		return sdktest.NewRequest(sdk.CommandIsInstalled).
			Settings(PNPMSettings{GlobalDir: dir}).
			Item(PNPMItem{ItemBase: sdk.ItemBase{ID: "marked"}, Package: "marked"}).Build()
	}
	execute := func(req sdk.Request) []sdk.Result {
		results, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).NotTo(HaveOccurred())
		return results
	}

	DescribeTable("uses the invoking account by default", func(command string) {
		req := check("")
		req.Command = command
		if command == sdk.CommandList {
			req.Items = nil
		}
		if command == sdk.CommandEnsureInstalled {
			fake.Script("pnpm", []string{"ls", "-g", "--json"}, sdktest.Response{
				Stdout: `[{"dependencies":{"marked":{"version":"15.0.7"}}}]`,
			})
		}
		results := execute(req)
		Expect(sudo.request.Command).To(Equal(command))
		Expect(sudo.writeCheck).To(BeEmpty())
		if command == sdk.CommandEnsureInstalled {
			Expect(results).To(Equal([]sdk.Result{{Item: "marked", Status: sdk.StatusAlreadyInstalled, Version: "15.0.7"}}))
		} else {
			Expect(fake.Calls("pnpm")).To(BeEmpty())
		}
	}, Entry("install", sdk.CommandInstall), Entry("repeat install", sdk.CommandEnsureInstalled),
		Entry("status", sdk.CommandIsInstalled), Entry("list", sdk.CommandList),
		Entry("upgrade", sdk.CommandUpgrade), Entry("uninstall", sdk.CommandUninstall))

	It("uses the account for tilde, absolute and linked home directories without a write probe", func() {
		alias := filepath.Join(GinkgoT().TempDir(), "home")
		testhost.Symlink(GinkgoT(), home, alias)
		for _, dir := range []string{"~/pnpm", filepath.Join(home, "pnpm"), filepath.Join(alias, "new", "pnpm")} {
			req := check(dir)
			execute(req)
			Expect(sudo.request.Settings).To(MatchJSON(req.Settings))
			Expect(sudo.writeCheck).To(BeEmpty())
		}
	})

	It("drops root's PNPM_HOME and XDG data directory from the user copy", func() {
		GinkgoT().Setenv("PNPM_HOME", filepath.Join(root, "pnpm"))
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
		execute(check(""))
		Expect(sudo.env).NotTo(BeEmpty())
		Expect(sudo.env).NotTo(HaveKey("PNPM_HOME"))
		Expect(os.Getenv("PNPM_HOME")).To(Equal(filepath.Join(root, "pnpm")))
		Expect(sudo.env).NotTo(HaveKey("XDG_DATA_HOME"))
	})

	It("preserves a custom PNPM_HOME and XDG location", func() {
		custom := filepath.Join(home, "tools")
		GinkgoT().Setenv("PNPM_HOME", custom)
		GinkgoT().Setenv("XDG_DATA_HOME", home)
		execute(check(""))
		Expect(sudo.env).To(HaveKeyWithValue("PNPM_HOME", custom))
		Expect(sudo.env).To(HaveKeyWithValue("XDG_DATA_HOME", home))
	})

	It("checks write permission on the deepest existing directory outside home", func() {
		base := GinkgoT().TempDir()
		execute(check(filepath.Join(base, "new", "pnpm")))
		Expect(sudo.writeCheck).To(Equal([]string{"-w", base}))
		Expect(sudo.request.Command).To(Equal(sdk.CommandIsInstalled))
	})

	DescribeTable("runs pnpm with root's HOME even when sudo keeps the user's", func(scope string, probes ...string) {
		GinkgoT().Setenv("HOME", home)
		sudo.denyWrite = true
		path := filepath.Join(os.Getenv("PATH"), "pnpm")
		Expect(os.WriteFile(path, []byte("#!/bin/sh\n: > \"$HOME/pnpm-ran\"\n"), 0o600)).To(Succeed())
		req := check("/usr/local")
		req.Options.Scope = scope
		execute(req)
		Expect(sudo.calls).To(ConsistOf(probes))
		Expect(filepath.Join(root, "pnpm-ran")).To(BeAnExistingFile())
	}, Entry("protected global_dir", "", "test"), Entry("system scope", "system"))

	DescribeTable("uses root's pnpm in a protected global directory", func(bin string) {
		sudo.denyWrite = true
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		dir := GinkgoT().TempDir()
		target := filepath.Join(dir, bin)
		Expect(os.MkdirAll(target, 0o750)).To(Succeed())
		program, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		testhost.Symlink(GinkgoT(), program, filepath.Join(target, "pnpm"))
		execute(check(dir))
		Expect(sudo.calls).To(Equal([]string{"test"}))
		Expect(fake.Calls("pnpm")).NotTo(BeEmpty())
	}, Entry("at the top level", ""), Entry("under bin", "bin"))

	It("reports the user's write error when root has no pnpm", func(ctx SpecContext) {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		sudo.denyWrite = true
		sudo.failure = errors.New("pnpm global_dir is not writable")
		req := check(GinkgoT().TempDir())
		req.Command = sdk.CommandInstall
		_, err := plugin.ExecuteRequest(ctx, req, nil)
		Expect(err).To(MatchError(ContainSubstring("not writable")))
		Expect(sudo.request.Command).To(Equal(sdk.CommandInstall))
	})

	It("propagates cancellation during a write probe", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sudo.cancel = cancel
		_, err := plugin.ExecuteRequest(ctx, check("/opt/pnpm"), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(fake.Calls("pnpm")).To(BeEmpty())
	})

	It("plans in the user's home without probing even for a system directory", func() {
		req := check("/opt/pnpm")
		req.Command, req.Options.DryRun = sdk.CommandInstall, true
		Expect(execute(req)).To(HaveEach(HaveField("Status", sdk.StatusPlanned)))
		Expect(os.Getenv("HOME")).To(Equal(home))
		Expect(sudo.calls).To(BeEmpty())
		Expect(fake.Calls("pnpm")).To(BeEmpty())
	})

	It("gives a dry run the real answer from the user's pnpm", func() {
		status, list := check(""), check("")
		list.Command, list.Items = sdk.CommandList, nil
		for _, req := range []sdk.Request{status, list} {
			req.Options.DryRun = true
			Expect(execute(req)).To(HaveEach(HaveField("Status", sdk.StatusInstalled)))
			Expect(sudo.request.Command).To(Equal(req.Command))
		}
		Expect(fake.Calls("pnpm")).To(BeEmpty())
	})

	It("handles metadata locally", func(ctx SpecContext) {
		for _, name := range []string{sdk.CommandSchema, sdk.CommandItemFromOperand, sdk.CommandDescribe} {
			req := sdktest.NewRequest(name).TargetCommand(sdk.CommandInstall).Build()
			_, _ = plugin.ExecuteRequest(ctx, req, nil)
		}
		Expect(sudo.calls).To(BeEmpty())
	})

	DescribeTable("stays in root's home", func(name string, system bool) {
		GinkgoT().Setenv("SUDO_USER", name)
		req := check("~/tools")
		if system {
			req.Options.Scope = string(sdk.ScopeSystem)
		}
		execute(req)
		Expect(fake.Calls("pnpm")[0].Args).To(ContainElement(filepath.Join(root, "tools")))
		Expect(sudo.calls).To(BeEmpty())
	}, Entry("plain root", "", false), Entry("sudo by root", "root", false), Entry("scope system", "alice", true))

	It("rejects an unknown invoking user", func(ctx SpecContext) {
		GinkgoT().Setenv("SUDO_USER", "missing")
		_, err := plugin.ExecuteRequest(ctx, check(""), nil)
		Expect(err).To(MatchError(ContainSubstring("missing")))
		Expect(fake.Calls("pnpm")).To(BeEmpty())
	})
})

var _ = It("describes pnpm permission errors without claiming sudo is never used", func() {
	file := filepath.Join(GinkgoT().TempDir(), "file")
	Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
	for _, err := range []error{
		ensureWritableGlobalDir(PNPMSettings{GlobalDir: file}),
		finishPNPM("add", []byte("EACCES"), os.ErrPermission),
	} {
		Expect(err).To(MatchError(ContainSubstring("global_dir")))
		Expect(err.Error()).NotTo(ContainSubstring("never runs"))
	}
})
