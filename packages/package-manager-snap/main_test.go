package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSnapPlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Snap Plugin Suite")
}

func snapReq(command string, opts map[string]any, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}, Options: opts})
	}
	return b.Build()
}

var _ = Describe("Snap Plugin", func() {
	var (
		tempDir string
		logFile string
		plugin  *SnapPlugin
	)

	BeforeEach(func() {
		tempDir = GinkgoT().TempDir()
		logFile = filepath.Join(tempDir, "recorded_commands.log")

		mockSnap := filepath.Join(tempDir, "snap")
		mockScript := `#!/bin/sh
if [ "$MOCK_SNAP_FAIL" = "1" ]; then
	echo "mock native failure" >&2
	exit 42
fi
for a in "$@"; do printf '%s\n' "$a" >> "` + logFile + `"; done
exit 0
`
		Expect(os.WriteFile(mockSnap, []byte(mockScript), 0755)).To(Succeed())

		mockSudo := filepath.Join(tempDir, "sudo")
		mockSudoScript := `#!/bin/sh
while [ $# -gt 0 ]; do
	case "$1" in
		--) shift; break;;
		-u) shift 2;;
		-*) shift;;
		*) break;;
	esac
done
[ $# -eq 0 ] && exit 0
exec "$@"
`
		Expect(os.WriteFile(mockSudo, []byte(mockSudoScript), 0755)).To(Succeed())

		GinkgoT().Setenv("PATH", tempDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		// The macOS default would open a real administrator prompt instead of the mock sudo.
		adapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = adapter })
		sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{}
		plugin = NewSnapPlugin()
	})

	Describe("Update Command", func() {
		It("records snap refresh when updating all snaps with no arguments", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
			Expect(err).NotTo(HaveOccurred())

			content, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(Equal("refresh\n"))
		})

		It("records snap refresh with selected snap names", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq("update", nil, "core", "firefox"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))

			content, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(Equal("refresh\ncore\nfirefox\n"))
		})

		It("records snap refresh with channel option", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			_, err := sdktest.RunProvider(context.Background(), plugin, snapReq("update", map[string]any{"channel": "candidate"}, "vlc"))
			Expect(err).NotTo(HaveOccurred())

			content, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(Equal("refresh\n--channel=candidate\nvlc\n"))
		})

		It("records snap refresh with provider settings", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			req := sdktest.NewRequest("update").
				Settings(SnapSettings{Channel: "candidate"}).
				Item(sdk.PackagesItem{ID: "vlc", Packages: []string{"vlc"}}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())

			content, err := os.ReadFile(logFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")).
				To(Equal([]string{"refresh", "--channel=candidate", "vlc"}))
		})

		It("prints the runtime refresh message to stdout", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			r, w, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			orig := os.Stdout
			os.Stdout = w
			_, err = sdktest.RunProvider(context.Background(), plugin, snapReq("update", nil, "core", "firefox"))
			os.Stdout = orig
			Expect(w.Close()).To(Succeed())
			out, readErr := io.ReadAll(r)
			Expect(readErr).NotTo(HaveOccurred())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(out)).To(ContainSubstring("Refreshing packages: core, firefox\n"))
		})

		It("preserves native failure exit status when snap refresh fails", func() {
			testhost.SkipOnWindows(GinkgoT(), "the fake snap and sudo are shell scripts")
			GinkgoT().Setenv("MOCK_SNAP_FAIL", "1")
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, sdktest.NewRequest("update").Build(), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	})

	Describe("Plugin Metadata & Protocol v2", func() {
		It("exposes protocol v2 manifest fields and update command", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Name).To(Equal("package-manager-snap"))
			Expect(info.Provides).To(Equal([]string{"snap"}))
			Expect(info.Roles).To(Equal([]string{"desktop-apps"}))
			Expect(info.SupportsDescribe).To(BeTrue())

			var updateCmd *sdk.PluginCommand
			for _, cmd := range info.Commands {
				if cmd.Name == "update" {
					c := cmd
					updateCmd = &c
					break
				}
			}
			Expect(updateCmd).NotTo(BeNil())
			Expect(updateCmd.Description).To(Equal("Update installed snaps"))
			Expect(updateCmd.Usage).To(ContainSubstring("Refresh"))
		})

		It("refuses requests with a mismatched api_version", func() {
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				APIVersion(sdk.APIVersion + 1).
				Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("API version"))
		})

		It("returns a schema response for the built-in schema command", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).NotTo(BeEmpty())
		})

		It("returns error for unknown command", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("invalid-cmd").Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unknown command"))
		})
	})
})
