package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-nixpkgs"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Nix execution after sudo policy changes", func() {
	It("keeps the resolved executable, caller directory, and user identity after secure_path and cwd reset", func() {
		testhost.SkipOnWindows(GinkgoT(), "the fake nix-env and sudo are shell scripts")
		// The working directory has symlinks such as macOS's /var resolved.
		root, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		bin := filepath.Join(root, "bin")
		caller := filepath.Join(root, "caller with spaces")
		Expect(os.MkdirAll(bin, 0o700)).To(Succeed())
		Expect(os.MkdirAll(caller, 0o700)).To(Succeed())
		old, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Chdir(caller)).To(Succeed())
		defer func() { Expect(os.Chdir(old)).To(Succeed()) }()
		log := filepath.Join(root, "log")
		GinkgoT().Setenv("LOG", log)
		GinkgoT().Setenv("PATH", bin)
		GinkgoT().Setenv("SUDO_USER", "builder")
		Expect(os.WriteFile(filepath.Join(bin, "nix-env"), []byte("#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$HOME\" \"$USER\" \"$LOGNAME\" \"$@\" >> \"$LOG\"\n"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n[ \"$1\" = -n ] && shift\n[ \"$1\" = -H ] && shift\n[ \"$1\" = -u ] && shift 2\n[ \"$1\" = -- ] && shift\nPATH=/usr/bin:/bin\nexport PATH\ncd /\nexec \"$@\"\n"), 0o700)).To(Succeed())
		resolver, adapter, command := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter, sdk.NewCommandContext
		defer func() {
			sdk.NewPrivilegeResolver = resolver
			sdk.DefaultPrivilegeAdapter = adapter
			sdk.NewCommandContext = command
		}()
		sdk.NewPrivilegeResolver = elevatedResolver(root)
		sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{}
		sdk.NewCommandContext = exec.CommandContext
		plugin := main.NewNixpkgsPlugin()
		_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandList))
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).To(Succeed())
		data, err := os.ReadFile(log)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Split(strings.TrimSpace(string(data)), "\n")).To(Equal([]string{caller, root, "builder", "builder", "--query", "--installed", caller, root, "builder", "builder", "--install", "git"}))
	})
})
