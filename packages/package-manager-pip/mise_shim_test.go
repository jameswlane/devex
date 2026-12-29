package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("mise shims on PATH", func() {
	var shims, bin, log string
	var plugin *PipPlugin
	const dead = `echo "$1" >> "$LOG"
echo "mise ERROR No version is set for shim: ${0##*/}" >&2
exit 1`
	const live = `if [ "$1" = "--no-input" ]; then shift; fi
echo "$0 $1" >> "$LOG"
echo '{}'`

	write := func(dir, name, script string) {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, name), []byte(script+"\n"), 0o700)).To(Succeed()) //nolint:gosec // test executable
	}
	run := func(req sdk.Request) {
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
	}
	list := func() { run(sdktest.NewRequest(sdk.CommandList).Build()) }

	BeforeEach(func() {
		root := GinkgoT().TempDir()
		GinkgoT().Chdir(root)
		testhost.SetHome(GinkgoT(), root)
		shims, bin, log = filepath.Join(root, "shims"), filepath.Join(root, "bin"), filepath.Join(root, "calls")
		GinkgoT().Setenv("LOG", log)
		GinkgoT().Setenv("MISE_SHIMS_DIR", shims)
		GinkgoT().Setenv("MISE_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", root)
		GinkgoT().Setenv("PATH", shims+string(os.PathListSeparator)+bin)

		plugin = NewPipPlugin()
	})

	It("leaves PATH alone when cancelled during the probe", func() {
		name := "pip"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		write(shims, name, "")
		write(bin, name, "")
		before := os.Getenv("PATH")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, path string, args ...string) *exec.Cmd {
			Expect(args).To(Equal([]string{"--version"}))
			cancel()
			return exec.CommandContext(ctx, path, args...)
		}
		_, err := plugin.ExecuteRequest(ctx, sdktest.NewRequest(sdk.CommandList).Build(), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(os.Getenv("PATH")).To(Equal(before))
	})

	Context("with executable stand-ins", func() {
		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("uses POSIX shell scripts")
			}
			original := sdk.NewCommandContext
			sdk.NewCommandContext = exec.CommandContext
			DeferCleanup(func() { sdk.NewCommandContext = original })
			write(bin, "pip", "#!/bin/sh\n"+live)
		})

		It("moves the dead shim and all its aliases behind the command and its env node interpreter", func() {
			write(shims, "pip", "#!/bin/sh\n"+dead)
			write(shims, "node", "#!/bin/sh\n"+dead)
			write(bin, "pip", "#!/usr/bin/env node\n"+live)
			write(bin, "node", "#!/bin/sh\nexec /bin/sh \"$@\"")
			alias := filepath.Join(GinkgoT().TempDir(), "linked")
			Expect(os.Symlink(shims, alias)).To(Succeed())
			GinkgoT().Setenv("PATH", alias+":"+shims+":"+bin)
			list()
			Expect(os.ReadFile(log)).To(Equal([]byte("--version\n" + bin + "/pip list\n")))
			Expect(os.Getenv("PATH")).To(Equal(bin + ":" + alias + ":" + shims))
		})

		It("keeps a working shim first", func() {
			write(shims, "pip", "#!/bin/sh\n"+live)
			list()
			Expect(os.ReadFile(log)).To(ContainSubstring(shims + "/pip list"))
		})

		It("reports mise's own message when there is no fallback", func() {
			write(shims, "pip", "#!/bin/sh\n"+dead)
			GinkgoT().Setenv("PATH", shims)
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
			Expect(err).To(MatchError(ContainSubstring("No version is set for shim: pip")))
			Expect(os.Getenv("PATH")).To(Equal(shims))
		})

		It("does not probe an ordinary pip", func() {
			list()
			Expect(os.ReadFile(log)).To(Equal([]byte(bin + "/pip list\n")))
		})

		It("does not run the shim for a dry run, describe or schema", func() {
			write(shims, "pip", "#!/bin/sh\n"+dead)
			req := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{Packages: []string{"requests"}}).DryRun(true).Build()
			run(req)
			run(sdktest.NewRequest(sdk.CommandList).DryRun(true).Build())
			req.Command = sdk.CommandIsInstalled
			run(req)
			req.Command = "search"
			run(req)
			write(shims, "python3", "#!/bin/sh\n"+dead)
			run(sdktest.NewRequest("create-venv").DryRun(true).Build())
			req.Command = sdk.CommandInstall
			_, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			run(sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(log).NotTo(BeAnExistingFile())
		})

		DescribeTable("uses the later interpreter for create-venv", func(python string) {
			write(shims, python, "#!/bin/sh\n"+dead)
			write(bin, python, "#!/bin/sh\necho \"$*\" >> \"$LOG\"")
			run(sdktest.NewRequest("create-venv").Settings(PipSettings{User: true, Name: "testenv"}).Build())
			Expect(os.ReadFile(log)).To(ContainSubstring("-m venv testenv"))
		}, Entry("python3", "python3"), Entry("python", "python"))

		DescribeTable("checks pip before running", func(command, arg string) {
			write(shims, "pip", "#!/bin/sh\n"+dead)
			req := sdktest.NewRequest(command).Settings(PipSettings{User: true, File: "req.txt"})
			if command == sdk.CommandIsInstalled {
				req.Item(sdk.PackagesItem{Packages: []string{"requests"}})
			}
			run(req.Build())
			Expect(os.ReadFile(log)).To(ContainSubstring(bin + "/pip " + arg))
		}, Entry("is-installed", sdk.CommandIsInstalled, "show"), Entry("freeze", "freeze", "freeze"), Entry("update", "update", "install"))
	})
})
