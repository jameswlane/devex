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
	var plugin *NPMPlugin
	const dead = `echo "$1" >> "$LOG"
echo "mise ERROR No version is set for shim: ${0##*/}" >&2
exit 1`
	const live = `echo "$0 $1" >> "$LOG"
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

		plugin = NewNPMPlugin()
	})

	It("leaves PATH alone when cancelled during the probe", func() {
		name := "npm"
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
			write(bin, "npm", "#!/bin/sh\n"+live)
		})

		It("moves the dead shim and all its aliases behind the command and its env node interpreter", func() {
			write(shims, "npm", "#!/bin/sh\n"+dead)
			write(shims, "node", "#!/bin/sh\n"+dead)
			write(bin, "npm", "#!/usr/bin/env node\n"+live)
			write(bin, "node", "#!/bin/sh\nexec /bin/sh \"$@\"")
			alias := filepath.Join(GinkgoT().TempDir(), "linked")
			Expect(os.Symlink(shims, alias)).To(Succeed())
			GinkgoT().Setenv("PATH", alias+":"+shims+":"+bin)
			list()
			Expect(os.ReadFile(log)).To(Equal([]byte("--version\n" + bin + "/npm ls\n")))
			Expect(os.Getenv("PATH")).To(Equal(bin + ":" + alias + ":" + shims))
		})

		It("keeps a working shim first", func() {
			GinkgoT().Setenv("PREFIX", bin)
			write(shims, "npm", "#!/bin/sh\n"+`[ "$npm_config_prefix" = "$PREFIX" ] || exit 1`+"\n"+live)
			write(shims, "node", "#!/bin/sh\n"+dead)
			write(bin, "node", "#!/bin/sh\nexit 0")
			run(sdktest.NewRequest(sdk.CommandList).Settings(NPMSettings{GlobalDir: bin}).Build())
			Expect(os.ReadFile(log)).To(Equal([]byte(shims + "/npm --version\n" + shims + "/npm ls\n")))
		})

		It("reports mise's own message when there is no fallback", func() {
			write(shims, "npm", "#!/bin/sh\n"+dead)
			GinkgoT().Setenv("PATH", shims)
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
			Expect(err).To(MatchError(ContainSubstring("No version is set for shim: npm")))
			Expect(os.Getenv("PATH")).To(Equal(shims))
		})

		It("does not probe an ordinary npm", func() {
			list()
			Expect(os.ReadFile(log)).To(Equal([]byte(bin + "/npm ls\n")))
		})

		It("does not run the shim for a dry run, describe or schema", func() {
			write(shims, "npm", "#!/bin/sh\n"+dead)
			req := sdktest.NewRequest(sdk.CommandInstall).Item(NPMItem{Package: "typescript"}).DryRun(true).Build()
			run(req)
			_, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			run(sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(log).NotTo(BeAnExistingFile())
		})

		It("runs npm when the node shim is dead and there is no other node", func() {
			write(shims, "node", "#!/bin/sh\n"+dead)
			before := os.Getenv("PATH")
			list()
			Expect(os.ReadFile(log)).To(ContainSubstring(bin + "/npm ls"))
			Expect(os.Getenv("PATH")).To(Equal(before))
		})

		It("skips a dead node shim even when npm itself is outside mise", func() {
			write(shims, "node", "#!/bin/sh\n"+dead)
			write(bin, "npm", "#!/usr/bin/env node\n"+live)
			write(bin, "node", "#!/bin/sh\nexec /bin/sh \"$@\"")
			list()
			Expect(os.ReadFile(log)).To(ContainSubstring(bin + "/npm ls"))
		})
	})
})
