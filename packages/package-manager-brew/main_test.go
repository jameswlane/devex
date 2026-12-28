package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPrivilege(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Brew privilege suite") }

var _ = Describe("Brew user operations", func() {
	It("declares every Homebrew operation as user scope and protocol v2 manifest", func() {
		info := NewBrewPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"brew"}))
		Expect(info.Roles).To(Equal([]string{"system-packages", "desktop-apps"}))
		Expect(info.SupportsDescribe).To(BeTrue())
		for _, command := range info.Commands {
			if command.Name == sdk.CommandItemFromOperand {
				// A pure conversion that never runs Homebrew needs no privilege.
				Expect(command.Privilege).To(BeNil())
				continue
			}
			Expect(command.Privilege).NotTo(BeNil())
			Expect(command.Privilege.Scope).To(Equal(sdk.ScopeUser))
		}
	})

	It("refuses requests with a mismatched api_version", func() {
		req := sdktest.NewRequest(sdk.CommandIsInstalled).
			APIVersion(sdk.APIVersion + 1).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("API version"))
	})

	It("returns a schema response for the built-in schema command", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).NotTo(BeEmpty())
	})

	It("runs install as the current non-root user and preserves native failure", func() {
		testhost.SkipOnWindows(GinkgoT(), "the fake brew is a shell script")
		if os.Geteuid() == 0 {
			Skip("requires a non-root runner; root policy is covered by SDK contract tests")
		}
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\nexit 42\n"), 0755)).To(Succeed())
		GinkgoT().Setenv("PATH", dir)
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).
			Build()
		var stdout, stderr bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), NewBrewPlugin(), req, &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
	})
})
