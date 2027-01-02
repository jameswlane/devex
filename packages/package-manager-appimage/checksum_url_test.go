package main

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("AppImages with a checksum file (#852)", func() {
	const url = "https://vendor.test/latest/Tool.AppImage"
	const body = "AppImage fixture"
	var (
		files     map[string]string
		installed string
	)
	sum := sha512.Sum512([]byte(body))

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), "AppImage")
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		installed = filepath.Join(os.Getenv("HOME"), "Applications", "tool")
		files = map[string]string{url: body}
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = policyTransport(func(r *http.Request) (*http.Response, error) {
			content, ok := files[r.URL.String()]
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(content)), Request: r}
			if !ok {
				response.StatusCode = http.StatusNotFound
			}
			return response, nil
		})
	})

	request := func(command, checksumURL string) sdk.Request {
		return sdktest.NewRequest(command).Item(AppimageItem{
			PackagesItem: sdk.PackagesItem{ID: "tool"}, URL: url, InstalledBinary: "tool",
			Verification: sdk.ArtifactVerification{Policy: "required", ChecksumURL: checksumURL},
		}).Build()
	}

	DescribeTable("installs the AppImage when it matches", func(name, content string) {
		files["https://vendor.test/latest/"+name] = content
		_, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), request(sdk.CommandInstall, "https://vendor.test/latest/"+name))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(installed)).To(Equal([]byte(body)))
	},
		Entry("sidecar", "Tool.AppImage.sha256", fmt.Sprintf("%x  Tool.AppImage\n", sha256.Sum256([]byte(body)))),
		Entry("electron-builder", "latest-linux.yml", "files:\n  - url: Tool.AppImage\n    sha512: "+base64.StdEncoding.EncodeToString(sum[:])+"\n"),
	)

	It("restores a cached AppImage when the published digest is unchanged", func() {
		const sums = "https://vendor.test/SHA256SUMS"
		files[sums] = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		install := request(sdk.CommandInstall, sums)
		_, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), install)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(installed)).To(Succeed())
		delete(files, url)
		_, err = sdktest.RunProvider(context.Background(), NewAppimagePlugin(), install)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeAnExistingFile())
	})

	DescribeTable("keeps the installed AppImage when the check fails", func(content, message string) {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		Expect(os.MkdirAll(filepath.Dir(installed), 0o755)).To(Succeed())
		Expect(os.WriteFile(installed, []byte("old"), 0o755)).To(Succeed())
		files["https://vendor.test/SHA256SUMS"] = content
		_, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), request(sdk.CommandUpgrade, "https://vendor.test/SHA256SUMS"))
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(os.ReadFile(installed)).To(Equal([]byte("old")))
		Expect(os.ReadDir(filepath.Dir(installed))).To(HaveLen(1), "no partial download stays behind")
	},
		Entry("missing entry", strings.Repeat("0", 64)+"  Tool-1.0.AppImage\n", "has no entry"),
		Entry("mismatch", strings.Repeat("0", 64)+"  Tool.AppImage\n", "checksum mismatch"),
	)

	It("upgrades only when the checksum file lists another checksum", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		const sums = "https://vendor.test/SHA256SUMS"
		serve := func(content string) string {
			files[url] = content
			files[sums] = fmt.Sprintf("%x  Tool.AppImage\n", sha256.Sum256([]byte(content)))
			return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))
		}
		run := func(command string) sdk.Result {
			resp, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), request(command, sums))
			Expect(err).NotTo(HaveOccurred())
			return resp.Results[0]
		}
		first := serve("one")
		Expect(run(sdk.CommandUpgrade).Status).To(Equal(sdk.StatusNotInstalled))
		Expect(sdk.InstalledChecksum(run(sdk.CommandInstall))).To(Equal(first))
		files[url] = "not downloaded"
		Expect(run(sdk.CommandUpgrade).Status).To(Equal(sdk.StatusAlreadyInstalled))

		second := serve("two")
		result := run(sdk.CommandUpgrade)
		Expect(result.Status).To(Equal(sdk.StatusUpgraded))
		Expect(sdk.InstalledChecksum(result)).To(Equal(second))
		Expect(os.ReadFile(installed)).To(Equal([]byte("two")))

		// Installed again, or by an older DevEx: no record of the checksum.
		Expect(sdk.ForgetArtifactPin(pluginName, "tool")).To(Succeed())
		Expect(run(sdk.CommandUpgrade).Status).To(Equal(sdk.StatusAlreadyInstalled), "the same file again")
		files[url] = "not downloaded"
		Expect(run(sdk.CommandUpgrade).Status).To(Equal(sdk.StatusAlreadyInstalled), "now from the record")
	})

	It("leaves no folder behind when the check fails on a first install", func() {
		files["https://vendor.test/SHA256SUMS"] = strings.Repeat("0", 64) + "  Tool.AppImage\n"
		_, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), request(sdk.CommandInstall, "https://vendor.test/SHA256SUMS"))
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(filepath.Dir(installed)).NotTo(BeADirectory())
	})

	It("names the checksum file in the plan", func() {
		const sums = "https://vendor.test/SHA256SUMS"
		plan, err := sdktest.DescribeProvider(context.Background(), NewAppimagePlugin(), request(sdk.CommandInstall, sums))
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Downloads[0].Verification.ChecksumURL).To(Equal(sums))
	})
})
